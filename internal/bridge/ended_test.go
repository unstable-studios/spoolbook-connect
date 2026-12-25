package bridge

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

// The module stopped before the window was done, and reads it again: a print
// that ended, or was forgotten, isn't stored again with the weights of now, and
// doesn't take the open one's place.
func TestWindowReadAgain(t *testing.T) {
	t.Parallel()

	b, m, c, kv := setup(t)
	ctx := t.Context()
	at := c.now()
	weighs := func(g float64) {
		m.tools["p1"] = []Tool{{ToolID: "0", SpoolID: id(1), Remaining: g}}
		m.spools[1] = MaterialsSpool{ID: 1, Remaining: g}
	}
	start := func(n int) error {
		return b.OnJobStarted(ctx, "p1", JobStarted{JobID: fmt.Sprint("j", n), Started: at.Add(time.Duration(n) * time.Hour)})
	}
	settle := func() error {
		return b.OnJobSettled(ctx, "p1", JobSettled{JobID: "j1", Started: at.Add(time.Hour), Ended: at.Add(90 * time.Minute), Outcome: Finished})
	}
	window := func(read int) {
		// j2 never settles: j3's start forgets it
		for i, handle := range []func() error{
			func() error { return start(1) }, settle, func() error { return start(2) }, func() error { return start(3) },
		} {
			if err := handle(); err != nil {
				t.Fatalf("read %d, event %d: %v", read, i, err)
			}

			if read == 1 {
				weighs([]float64{790, 790, 780, 770}[i])
			}
		}
	}

	c.advance(time.Hour)
	weighs(800)
	window(1)

	b = newBridge(kv, m, c)
	settles, _ := b.settles(ctx)
	for _, s := range settles {
		b.Settle(ctx, s)
	}

	queued := func() string {
		out, _ := json.Marshal(pending(t, b))
		return string(out)
	}
	before := queued()
	c.advance(time.Hour)
	window(2)

	jobs, _ := b.Jobs(ctx)
	if len(jobs) != 1 || jobs[0].JobID != "j3" || jobs[0].Tools[0].Remaining != 780 {
		t.Errorf("open prints %+v", jobs)
	}

	settles, _ = b.settles(ctx)
	if now := queued(); now != before || len(settles) != 0 {
		t.Errorf("queued\n%s, was\n%s, settles %+v", now, before, settles)
	}

	// only as many as Connect can replay
	for n := range 40 {
		_ = b.noteEnded(ctx, Job{DeviceID: "p1", JobID: fmt.Sprint("k", n)})
	}

	if ended, _ := b.ended(ctx, "p1"); len(ended) != endedKept || ended[endedKept-1].JobID != "k39" {
		t.Errorf("kept %+v", ended)
	}
}

// Only the ended print's own events come again, with no later print to tell it
// by.
func TestEndedPrintReadAgain(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		settles bool
		grams   float64
	}{
		"settled":   {settles: true, grams: 10},
		"forgotten": {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			b, s, c := setupSilent(t)
			ctx := t.Context()
			start := JobStarted{JobID: "j1", Started: s.current.Started}
			settle := JobSettled{JobID: "j1", Started: start.Started, Ended: c.now().Add(time.Minute), Outcome: Finished}
			s.tools["p1"] = []Tool{{ToolID: "0", SpoolID: id(1), Remaining: 790}}
			s.spools[1] = MaterialsSpool{ID: 1, Remaining: 790}
			s.current = nil
			c.advance(2 * time.Minute)

			for range 2 {
				if tc.settles {
					_ = settled(b, ctx, "p1", settle)
				} else {
					b.Reconcile(ctx)
				}

				if err := b.OnJobStarted(ctx, "p1", start); err != nil {
					t.Fatal(err)
				}

				if jobs, _ := b.Jobs(ctx); len(jobs) != 0 {
					t.Fatalf("open again: %+v", jobs)
				}
			}

			if e := pending(t, b); tc.settles && (len(e) != 1 || e[0].Body.Print.Grams != tc.grams) {
				t.Errorf("queued %+v", e)
			}
		})
	}
}

// j1's settle waits behind an event that is tried again, and j2 started and was
// cancelled meanwhile: j2 is all Connect has now. j1 stays open for its settle,
// but not for good.
func TestSettleWaitingInTheStream(t *testing.T) {
	t.Parallel()

	begin := func(t *testing.T) (*Bridge, *silent, *clock) {
		b, s, c := setupSilent(t)
		c.advance(time.Hour)
		ended := c.now().Add(time.Minute)
		s.last = &DeviceJob{ID: "j2", Started: c.now(), Ended: &ended, Outcome: Cancelled}
		s.current = nil
		s.tools["p1"] = []Tool{{ToolID: "0", SpoolID: id(1), Remaining: 790}}
		s.spools[1] = MaterialsSpool{ID: 1, Remaining: 790}
		c.advance(SettleLag - time.Second)

		b.Reconcile(t.Context())
		if err := b.OnSpool(t.Context(), SpoolEvent{SpoolID: 1, Remaining: 790}, c.now()); err != nil {
			t.Fatal(err)
		}

		if jobs, _ := b.Jobs(t.Context()); len(jobs) != 1 || len(pending(t, b)) != 0 {
			t.Fatalf("open %+v, queued %+v", jobs, pending(t, b))
		}

		return b, s, c
	}

	t.Run("it comes", func(t *testing.T) {
		t.Parallel()

		b, _, c := begin(t)
		ev := JobSettled{JobID: "j1", Ended: c.now().Add(-SettleLag), Outcome: Finished}
		for range 2 {
			_ = settled(b, t.Context(), "p1", ev)
			c.advance(SettleLag)
			b.Reconcile(t.Context())
		}

		if e := pending(t, b); len(e) != 1 || e[0].Body.Print == nil || e[0].Body.Print.Grams != 10 {
			t.Errorf("queued %+v", e)
		}
	})

	t.Run("it was lost", func(t *testing.T) {
		t.Parallel()

		b, s, c := begin(t)
		c.advance(time.Second)
		// a print running since says nothing: the settle is from before j2
		s.current = &DeviceJob{ID: "j3", Started: c.now()}
		b.forgetJobs("p1")
		b.Reconcile(t.Context())

		settles, _ := b.settles(t.Context())
		for _, l := range settles {
			b.Settle(t.Context(), l)
		}

		jobs, _ := b.Jobs(t.Context())
		if e := pending(t, b); len(jobs) != 0 || len(e) != 1 || e[0].Body.Print != nil || *e[0].Body.Remaining != 790 {
			t.Errorf("open %+v, queued %+v", jobs, e)
		}
	})
}

// Connect only has a print from before this one: it doesn't know it any more,
// and no settle is on its way.
func TestEarlierPrintIsNoWait(t *testing.T) {
	t.Parallel()

	b, s, c := setupSilent(t)
	s.last = &DeviceJob{ID: "j0", Started: c.now().Add(-time.Minute)}
	s.current = nil
	b.Reconcile(t.Context())

	if jobs, _ := b.Jobs(t.Context()); len(jobs) != 0 {
		t.Errorf("open prints %+v", jobs)
	}
}

// A start given up on and read again after the printer's next one: the open
// print stays.
func TestOlderStartLeavesTheOpenPrint(t *testing.T) {
	t.Parallel()

	b, _, c, _ := setup(t)
	ctx := t.Context()
	_ = b.OnJobStarted(ctx, "p1", JobStarted{JobID: "j2", Started: c.now()})
	if err := b.OnJobStarted(ctx, "p1", JobStarted{JobID: "j1", Started: c.now().Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}

	if jobs, _ := b.Jobs(ctx); len(jobs) != 1 || jobs[0].JobID != "j2" {
		t.Errorf("open prints %+v", jobs)
	}
}

// A start handled after the print's end has no weight from before it. Its
// amount left goes, as of the end, and no print of 0 g.
func TestStartHandledAfterTheEnd(t *testing.T) {
	t.Parallel()

	b, m, c, _ := setup(t)
	ctx := t.Context()
	started, ended := c.now(), c.now().Add(5*time.Minute)
	c.advance(8 * time.Minute)
	m.tools["p1"] = []Tool{{ToolID: "0", SpoolID: id(1), Remaining: 790}}
	m.spools[1] = MaterialsSpool{ID: 1, Remaining: 790}

	_ = b.OnJobStarted(ctx, "p1", JobStarted{JobID: "j1", Started: started})
	if err := settled(b, ctx, "p1", JobSettled{JobID: "j1", Started: started, Ended: ended, Outcome: Finished}); err != nil {
		t.Fatal(err)
	}

	e := pending(t, b)
	if len(e) != 1 || e[0].Body.Print != nil || *e[0].Body.Remaining != 790 || e[0].Body.At != spoolbook.Stamp(ended) {
		t.Errorf("queued %+v", e)
	}

	if jobs, _ := b.Jobs(ctx); len(jobs) != 0 {
		t.Errorf("open prints %+v", jobs)
	}
}

// The clock was set back during a print, to before its start. The start was
// handled in time, so its grams count.
func TestClockSetBackDuringAPrint(t *testing.T) {
	t.Parallel()

	b, m, c, _ := setup(t)
	ctx := t.Context()
	started, ended := c.now(), c.now().Add(-time.Hour)
	m.tools["p1"] = []Tool{{ToolID: "0", SpoolID: id(1), Remaining: 800}}
	c.advance(time.Second)
	_ = b.OnJobStarted(ctx, "p1", JobStarted{JobID: "j1", Started: started})

	c.advance(-time.Hour)
	m.tools["p1"] = []Tool{{ToolID: "0", SpoolID: id(1), Remaining: 790}}
	m.spools[1] = MaterialsSpool{ID: 1, Remaining: 790}
	_ = settled(b, ctx, "p1", JobSettled{JobID: "j1", Started: started, Ended: ended, Outcome: Finished})

	if e := pending(t, b); len(e) != 1 || e[0].Body.Print == nil || e[0].Body.Print.Grams != 10 {
		t.Errorf("queued %+v", e)
	}
}

// One link that doesn't parse doesn't hold up the other spool of its print.
func TestBrokenLinkIsNone(t *testing.T) {
	t.Parallel()

	b, m, _, kv := setup(t)
	ctx := t.Context()
	var logged strings.Builder
	b.Log = slog.New(slog.NewTextHandler(&logged, nil))
	_ = kv.Put(ctx, "link/1", []byte("{"))
	m.tools["p1"] = []Tool{{ToolID: "0", SpoolID: id(1), Remaining: 500}, {ToolID: "1", SpoolID: id(2), Remaining: 400}}
	_ = b.OnJobStarted(ctx, "p1", JobStarted{JobID: "j1"})
	if err := b.OnSpool(ctx, SpoolEvent{SpoolID: 1, Remaining: 490}, time.Time{}); err != nil {
		t.Errorf("its event failed: %v", err)
	}

	m.tools["p1"][1].Remaining = 390
	m.spools[2] = MaterialsSpool{ID: 2, Remaining: 390}
	_ = settled(b, ctx, "p1", JobSettled{JobID: "j1", Outcome: Finished})

	e := pending(t, b)
	if len(e) != 1 || e[0].Spool != linkTo("s2") || e[0].Body.Print.Grams != 10 {
		t.Errorf("queued %+v", e)
	}

	// its event and its print's settle, and one warning
	if n := strings.Count(logged.String(), "unreadable link"); n != 1 || !strings.Contains(logged.String(), "spool=1 ") {
		t.Errorf("warned %d times: %s", n, logged.String())
	}
}
