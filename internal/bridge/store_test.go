package bridge

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/unstable-studios/spoolbook-connect/pkg/bridgekit"
)

var errBusy = errors.New("too many of this module's state calls are already running")

// busyKV refuses the next reads under each prefix in refuse, as Connect's
// store does while its slots are taken.
type busyKV struct {
	bridgekit.KV
	refuse map[string]int
}

func (k *busyKV) Get(ctx context.Context, key string) ([]byte, error) {
	for prefix, n := range k.refuse {
		if strings.HasPrefix(key, prefix) && n != 0 {
			k.refuse[prefix]--
			return nil, errBusy
		}
	}

	return k.KV.Get(ctx, key)
}

func setupBusy(t *testing.T) (*Bridge, *fakeMaterials, *busyKV) {
	t.Helper()

	_, m, c, mem := setup(t)
	kv := &busyKV{KV: mem, refuse: map[string]int{}}
	b := newBridge(kv, m, c)
	m.tools["p1"] = []Tool{{ToolID: "0", SpoolID: id(1), Remaining: 800}}

	if err := b.OnJobStarted(t.Context(), "p1", JobStarted{JobID: "j1"}); err != nil {
		t.Fatal(err)
	}

	return b, m, kv
}

// A store that refuses one read leaves the print where it is, and the event is
// tried again: held back then, and sent with the print.
func TestBusyStoreKeepsAPrint(t *testing.T) {
	t.Parallel()

	for _, prefix := range []string{jobPrefix, settlePrefix} {
		t.Run(prefix, func(t *testing.T) {
			t.Parallel()

			b, m, kv := setupBusy(t)
			ctx := t.Context()
			ended := JobSettled{JobID: "j1", Outcome: Finished}
			if prefix == settlePrefix {
				_ = b.OnJobSettled(ctx, "p1", ended)
			}

			kv.refuse[prefix] = 1
			ev := SpoolEvent{SpoolID: 1, Remaining: 790}
			if err := b.OnSpool(ctx, ev, time.Time{}); !errors.Is(err, errBusy) {
				t.Errorf("the event ended with %v", err)
			}

			if err := b.OnSpool(ctx, ev, time.Time{}); err != nil {
				t.Fatal(err)
			}

			if e := pending(t, b); len(e) != 0 {
				t.Fatalf("queued %+v while it prints", e)
			}

			m.tools["p1"] = []Tool{{ToolID: "0", SpoolID: id(1), Remaining: 790}}
			_ = settled(b, ctx, "p1", ended)
			if e := pending(t, b); len(e) != 1 || e[0].Body.Print == nil || e[0].Body.Print.Grams != 10 {
				t.Fatalf("queued %+v", e)
			}
		})
	}
}

// One that is there and doesn't parse still goes.
func TestUnreadablePrintIsRemoved(t *testing.T) {
	t.Parallel()

	b, _, kv := setupBusy(t)
	ctx := t.Context()
	_ = kv.Put(ctx, jobKey("p1", "j1"), []byte("{"))
	_ = kv.Put(ctx, settleKey("p2", "k1"), []byte("{"))

	if err := b.OnSpool(ctx, SpoolEvent{SpoolID: 1, Remaining: 790}, time.Time{}); err != nil {
		t.Fatal(err)
	}

	jobs, _ := kv.List(ctx, jobPrefix)
	settles, _ := kv.List(ctx, settlePrefix)
	if len(jobs) != 0 || len(settles) != 0 || len(pending(t, b)) != 1 {
		t.Errorf("kept %v and %v, queued %+v", jobs, settles, pending(t, b))
	}
}

// A replayed start doesn't take a later weight because the store was busy.
func TestBusyStoreKeepsTheFirstReading(t *testing.T) {
	t.Parallel()

	b, m, kv := setupBusy(t)
	ctx := t.Context()
	m.tools["p1"] = []Tool{{ToolID: "0", SpoolID: id(1), Remaining: 750}}
	kv.refuse[jobPrefix] = 1

	if err := b.OnJobStarted(ctx, "p1", JobStarted{JobID: "j1"}); !errors.Is(err, errBusy) {
		t.Errorf("the start ended with %v", err)
	}

	if jobs, _ := b.Jobs(ctx); len(jobs) != 1 || jobs[0].Tools[0].Remaining != 800 {
		t.Errorf("jobs %+v", jobs)
	}
}

// Settled from Connect's record while the store is busy: the amount isn't sent
// ahead of its print.
func TestBusyStoreAfterALostSettle(t *testing.T) {
	t.Parallel()

	b, _, kv := setupBusy(t)
	jobs, _ := b.Jobs(t.Context())
	ended := b.Now()
	b.Devices = fakeDevices{last: &DeviceJob{ID: "j1", Started: jobs[0].Started, Ended: &ended, Outcome: Finished}}

	// the first read is the settle's own
	reads := 0
	b.KV = getKV{kv, func(key string) error {
		if key == settleKey("p1", "j1") {
			if reads++; reads == 2 {
				return errBusy
			}
		}

		return nil
	}}

	if err := b.OnSpool(t.Context(), SpoolEvent{SpoolID: 1, Remaining: 790}, time.Time{}); !errors.Is(err, errBusy) || len(pending(t, b)) != 0 {
		t.Errorf("ended with %v, queued %+v", err, pending(t, b))
	}
}

// getKV asks check before each read.
type getKV struct {
	bridgekit.KV
	check func(key string) error
}

func (k getKV) Get(ctx context.Context, key string) ([]byte, error) {
	if err := k.check(key); err != nil {
		return nil, err
	}

	return k.KV.Get(ctx, key)
}

// A tool left out of the list would keep its mark in Spoolbook.
func TestBusyStoreFailsARelink(t *testing.T) {
	t.Parallel()

	b, _, kv := setupBusy(t)
	ctx := t.Context()
	_ = b.OnTool(ctx, ToolEvent{DeviceID: "p1", ToolID: "0", SpoolID: id(1)}, time.Time{})
	kv.refuse[onPrefix] = 1

	if err := b.Relinked(ctx, 1, nil); !errors.Is(err, errBusy) {
		t.Errorf("the relink ended with %v", err)
	}
}
