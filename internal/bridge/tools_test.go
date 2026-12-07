package bridge

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/unstable-studios/spoolbook-connect/pkg/bridgekit"
	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

type fakeNames map[string]string

func (n fakeNames) Name(_ context.Context, device string) (string, error) {
	name, ok := n[device]
	if !ok {
		return "", errors.New("no such printer")
	}

	return name, nil
}

var at = time.Date(2026, 12, 6, 21, 0, 0, 0, time.UTC)

func onTool(t *testing.T, b *Bridge, device, tool string, spool *int64, when time.Time) {
	t.Helper()

	if err := b.OnTool(context.Background(), ToolEvent{DeviceID: device, ToolID: tool, SpoolID: spool}, when); err != nil {
		t.Fatal(err)
	}
}

// toolEntries is the queued tool changes by spool id.
func toolEntries(t *testing.T, b *Bridge) map[string]spoolbook.Update {
	t.Helper()

	out := map[string]spoolbook.Update{}
	for _, e := range pending(t, b) {
		if e.Body.Loaded != nil || e.Body.Unloaded != nil {
			out[e.Spool.Spool] = e.Body
		}
	}

	return out
}

func TestOnToolLoadsALinkedSpool(t *testing.T) {
	t.Parallel()

	b, _, _, _ := setup(t)
	b.Names = fakeNames{"xl": "XL\nfront"}
	woken := 0
	b.Wake = func() { woken++ }

	onTool(t, b, "xl", "2", id(1), at)

	got := toolEntries(t, b)
	want := spoolbook.Loaded{Printer: "xl", Name: "XL front", Tool: 2, At: "2026-12-06T21:00:00Z"}
	if l := got["s1"].Loaded; l == nil || *l != want || len(got) != 1 {
		t.Fatalf("queued = %+v", got)
	}

	if woken != 1 {
		t.Errorf("woken %d times", woken)
	}
}

func TestOnToolSwapUnloadsTheOldSpoolAndLoadsTheNew(t *testing.T) {
	t.Parallel()

	b, _, _, _ := setup(t)
	onTool(t, b, "xl", "0", id(1), at)
	if _, err := b.Outbox.Flush(context.Background(), okSender{}); err != nil {
		t.Fatal(err)
	}

	onTool(t, b, "xl", "0", id(2), at.Add(time.Minute))

	got := toolEntries(t, b)
	if u := got["s1"].Unloaded; u == nil || *u != (spoolbook.Unloaded{Printer: "xl", Tool: 0, At: "2026-12-06T21:01:00Z"}) {
		t.Errorf("s1 = %+v", got["s1"])
	}

	if l := got["s2"].Loaded; l == nil || l.Printer != "xl" || l.Tool != 0 || l.Name != "" {
		t.Errorf("s2 = %+v", got["s2"])
	}
}

func TestOnToolSameSpoolAgainSendsNothing(t *testing.T) {
	t.Parallel()

	b, _, _, _ := setup(t)
	onTool(t, b, "xl", "0", id(1), at)
	if _, err := b.Outbox.Flush(context.Background(), okSender{}); err != nil {
		t.Fatal(err)
	}

	onTool(t, b, "xl", "0", id(1), at.Add(time.Hour))

	if got := toolEntries(t, b); len(got) != 0 {
		t.Errorf("queued = %+v", got)
	}
}

func TestOnToolUnloadClearsTheTool(t *testing.T) {
	t.Parallel()

	b, _, _, kv := setup(t)
	onTool(t, b, "xl", "0", id(1), at)
	onTool(t, b, "xl", "0", nil, at.Add(time.Minute))

	if u := toolEntries(t, b)["s1"].Unloaded; u == nil || u.Tool != 0 {
		t.Errorf("s1 = %+v", toolEntries(t, b)["s1"])
	}

	if _, err := kv.Get(context.Background(), onKey("xl", "0")); !errors.Is(err, bridgekit.ErrNotFound) {
		t.Errorf("tool still kept: %v", err)
	}

	// spool_id 0 is no spool too
	onTool(t, b, "xl", "1", id(2), at)
	onTool(t, b, "xl", "1", id(0), at.Add(time.Minute))

	if u := toolEntries(t, b)["s2"].Unloaded; u == nil || u.Tool != 1 {
		t.Errorf("s2 = %+v", toolEntries(t, b)["s2"])
	}
}

func TestOnToolMovedBetweenToolsInEitherOrder(t *testing.T) {
	t.Parallel()

	for _, newFirst := range []bool{false, true} {
		b, _, _, _ := setup(t)
		onTool(t, b, "xl", "0", id(1), at)
		if _, err := b.Outbox.Flush(context.Background(), okSender{}); err != nil {
			t.Fatal(err)
		}

		if newFirst {
			onTool(t, b, "xl", "1", id(1), at.Add(time.Minute))
			onTool(t, b, "xl", "0", nil, at.Add(time.Minute))
		} else {
			onTool(t, b, "xl", "0", nil, at.Add(time.Minute))
			onTool(t, b, "xl", "1", id(1), at.Add(time.Minute))
		}

		if l := toolEntries(t, b)["s1"].Loaded; l == nil || l.Tool != 1 {
			t.Errorf("newFirst=%v: s1 = %+v", newFirst, toolEntries(t, b)["s1"])
		}
	}
}

func TestOnToolUnlinkedSpoolIsKeptButNotSent(t *testing.T) {
	t.Parallel()

	b, _, _, kv := setup(t)
	onTool(t, b, "xl", "0", id(9), at)

	if got := toolEntries(t, b); len(got) != 0 {
		t.Errorf("queued = %+v", got)
	}

	if raw, err := kv.Get(context.Background(), onKey("xl", "0")); err != nil || string(raw) != "9" {
		t.Errorf("kept %q, %v", raw, err)
	}

	// the linked spool that replaces it goes on; the unlinked one sends nothing
	onTool(t, b, "xl", "0", id(1), at)

	if got := toolEntries(t, b); len(got) != 1 || got["s1"].Loaded == nil {
		t.Errorf("queued = %+v", got)
	}
}

func TestOnToolWithoutASpoolbookNumberSendsNothing(t *testing.T) {
	t.Parallel()

	b, _, _, kv := setup(t)
	onTool(t, b, "xl", "1.2", id(1), at)

	if got := toolEntries(t, b); len(got) != 0 {
		t.Errorf("queued = %+v", got)
	}

	if _, err := kv.Get(context.Background(), onKey("xl", "1.2")); err != nil {
		t.Errorf("tool not kept: %v", err)
	}
}

func TestOnToolWithoutATimeUsesNow(t *testing.T) {
	t.Parallel()

	b, _, c, _ := setup(t)
	onTool(t, b, "xl", "0", id(1), time.Time{})

	if l := toolEntries(t, b)["s1"].Loaded; l == nil || l.At != spoolbook.Stamp(c.now()) {
		t.Errorf("s1 = %+v", toolEntries(t, b)["s1"])
	}
}

func TestOnToolNeedsAPrinterAndTool(t *testing.T) {
	t.Parallel()

	b, _, _, _ := setup(t)
	if err := b.OnTool(context.Background(), ToolEvent{ToolID: "0", SpoolID: id(1)}, at); err == nil {
		t.Error("no error for a missing printer")
	}
}

func TestPrinterNameIsClipped(t *testing.T) {
	t.Parallel()

	b, _, _, _ := setup(t)
	long := ""
	for range 60 {
		long += "😀"
	}

	b.Names = fakeNames{"xl": long}
	if got := b.printerName(context.Background(), "xl"); len([]rune(got)) != 50 {
		t.Errorf("name is %d runes", len([]rune(got)))
	}

	if got := b.printerName(context.Background(), "mk4"); got != "" {
		t.Errorf("unknown printer named %q", got)
	}
}

// okSender takes every write.
type okSender struct{}

func (okSender) Send(context.Context, spoolbook.Spool, spoolbook.Update) (spoolbook.Result, error) {
	return spoolbook.Result{Changed: true}, nil
}
