package bridge

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/unstable-studios/spoolbook-connect/pkg/bridgekit"
	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

// Materials told of 5 g more while the print settled, and doesn't answer the
// last look: it is tried again, and the amount goes as of when it was told.
func TestLastLookIsTriedAgain(t *testing.T) {
	t.Parallel()

	b, m, c, _ := setup(t)
	ctx := t.Context()
	s := &silent{fakeMaterials: m, asked: map[string]int{}, fails: map[string]int{"spool": 3}}
	b.Materials = s
	m.tools["p1"] = []Tool{{ToolID: "0", SpoolID: id(1), Remaining: 800}}
	_ = b.OnJobStarted(ctx, "p1", JobStarted{JobID: "j1"})
	m.tools["p1"] = []Tool{{ToolID: "0", SpoolID: id(1), Remaining: 790}}
	m.spools[1] = MaterialsSpool{ID: 1, Remaining: 785}
	_ = b.OnJobSettled(ctx, "p1", JobSettled{JobID: "j1", Outcome: Finished})

	told := c.now()
	_ = b.OnSpool(ctx, SpoolEvent{SpoolID: 1, Remaining: 785}, told)
	settles, _ := b.settles(ctx)
	b.Settle(ctx, settles[0])

	e := pending(t, b)
	if len(e) != 2 || e[0].Body.Print.Grams != 10 || *e[1].Body.Remaining != 785 || e[1].Body.At != spoolbook.Stamp(told) {
		t.Fatalf("queued %+v", e)
	}

	if left, _ := b.settles(ctx); len(left) != 0 || s.asked["spool"] != 4 {
		t.Errorf("settles %+v after %v", left, s.asked)
	}
}

// The module stops before the last look gets an answer. After the restart it
// looks again, without the print; an amount nobody told of is as of the first
// look, and a new one doesn't wait for it.
func TestLastLookSurvivesARestart(t *testing.T) {
	t.Parallel()

	b, m, c, kv := setup(t)
	m.tools["p1"] = []Tool{{ToolID: "0", SpoolID: id(1), Remaining: 800}}
	m.tools["p2"] = []Tool{{ToolID: "0", SpoolID: id(2), Remaining: 400}}
	for _, p := range []string{"p1", "p2"} {
		_ = b.OnJobStarted(t.Context(), p, JobStarted{JobID: "j1"})
		_ = b.OnJobSettled(t.Context(), p, JobSettled{JobID: "j1", Outcome: Finished})
	}

	// each settle until its last look waits to try again
	b.Materials = &silent{fakeMaterials: m, asked: map[string]int{}, fails: map[string]int{"spool": 2}}
	looked := map[string]time.Time{}
	sleep := b.Sleep
	settles, _ := b.settles(t.Context())
	for _, s := range settles {
		ctx, stop := context.WithCancel(t.Context())
		b.Sleep = func(ctx context.Context, d time.Duration) error {
			var now Settle
			_ = bridgekit.GetJSON(ctx, kv, settleKey(s.Job.DeviceID, s.Job.JobID), &now)
			if now.Recorded {
				looked[s.Job.DeviceID] = c.now()
				stop()
			}

			_ = sleep(ctx, d)

			return ctx.Err()
		}
		b.Settle(ctx, s)
		stop()
	}

	if e := pending(t, b); len(e) != 2 || len(looked) != 2 {
		t.Fatalf("queued %+v, looked %v", e, looked)
	}

	c.advance(3 * time.Hour)
	b = newBridge(kv, m, c)
	m.spools[1], m.spools[2] = MaterialsSpool{ID: 1, Remaining: 785}, MaterialsSpool{ID: 2, Remaining: 390}

	_ = b.OnSpool(t.Context(), SpoolEvent{SpoolID: 2, Remaining: 390}, c.now())
	if e := pending(t, b); len(e) != 3 || *e[2].Body.Remaining != 390 {
		t.Fatalf("queued %+v", e)
	}

	settles, _ = b.settles(t.Context())
	for _, s := range settles {
		b.Settle(t.Context(), s)
	}

	e := pending(t, b)
	if len(e) != 4 || e[3].Body.Print != nil || *e[3].Body.Remaining != 785 || e[3].Body.At != spoolbook.Stamp(looked["p1"]) {
		t.Fatalf("queued %+v, looked %v", e, looked)
	}
}

// A print that never settles is forgotten: what its spools reported meanwhile
// was held back, and goes, also when Materials doesn't answer at first.
func TestForgottenPrintSendsWhatItHeldBack(t *testing.T) {
	t.Parallel()

	for name, forget := range map[string]func(b *Bridge, s *silent, c *clock){
		"Connect has another print": func(b *Bridge, s *silent, c *clock) {
			s.current = &DeviceJob{ID: "j2", Started: c.now()}
			b.Reconcile(context.Background())
		},
		"another spool of it reports": func(b *Bridge, s *silent, c *clock) {
			s.current = &DeviceJob{ID: "j2", Started: c.now()}
			_ = b.OnSpool(context.Background(), SpoolEvent{SpoolID: 2, Remaining: 300}, time.Time{})
		},
		"the printer starts another": func(b *Bridge, s *silent, _ *clock) {
			s.tools["p1"] = nil
			_ = b.OnJobStarted(context.Background(), "p1", JobStarted{JobID: "j2"})
		},
		"after 48 hours": func(b *Bridge, _ *silent, c *clock) {
			c.advance(JobExpiry)
			b.Reconcile(context.Background())
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			b, s, c := setupSilent(t, Tool{ToolID: "1", SpoolID: id(2), Remaining: 310})
			ctx := t.Context()
			told := c.now()
			_ = b.OnSpool(ctx, SpoolEvent{SpoolID: 1, Remaining: 790}, told)
			s.spools[1], s.spools[2] = MaterialsSpool{ID: 1, Remaining: 790}, MaterialsSpool{ID: 2, Remaining: 300}
			if e := pending(t, b); len(e) != 0 {
				t.Fatalf("queued %+v while it prints", e)
			}

			c.advance(time.Minute)
			s.fails = map[string]int{"spool": 1}
			forget(b, s, c)
			settles, _ := b.settles(ctx)
			for _, l := range settles {
				b.Settle(ctx, l)
			}

			var sent []bridgekit.Entry
			for _, e := range pending(t, b) {
				if e.Spool == linkTo("s1") {
					sent = append(sent, e)
				}
			}

			if len(sent) != 1 || *sent[0].Body.Remaining != 790 || sent[0].Body.Print != nil || sent[0].Body.At != spoolbook.Stamp(told) {
				t.Errorf("queued %+v", sent)
			}

			if left, _ := b.settles(ctx); len(left) != 0 {
				t.Errorf("settles %+v", left)
			}
		})
	}
}

// noDeleteKV refuses the next delete of one key.
type noDeleteKV struct {
	bridgekit.KV
	key string
}

func (k *noDeleteKV) Delete(ctx context.Context, key string) error {
	if key == k.key {
		k.key = ""
		return errors.New("busy")
	}

	return k.KV.Delete(ctx, key)
}

// The settle is stored and the print's own record isn't removed. The event
// comes again, and the print is settled once, with nothing left behind.
func TestSettleRemovesAPrintLeftBehind(t *testing.T) {
	t.Parallel()

	b, m, c, _ := setup(t)
	ctx := t.Context()
	b.KV = &noDeleteKV{KV: b.KV, key: jobKey("p1", "j1")}
	started, ended := c.now(), c.now().Add(time.Hour)
	b.Devices = fakeDevices{last: &DeviceJob{ID: "j1", Started: started, Ended: &ended, Outcome: Finished}}
	m.tools["p1"] = []Tool{{ToolID: "0", SpoolID: id(1), Remaining: 800}}
	m.spools[1] = MaterialsSpool{ID: 1, Remaining: 790}
	_ = b.OnJobStarted(ctx, "p1", JobStarted{JobID: "j1", Started: started})
	m.tools["p1"] = []Tool{{ToolID: "0", SpoolID: id(1), Remaining: 790}}

	ev := JobSettled{JobID: "j1", Started: started, Ended: ended, Outcome: Finished}
	if err := b.OnJobSettled(ctx, "p1", ev); err == nil {
		t.Error("the failed delete went unreported")
	}

	_ = settled(b, ctx, "p1", ev)
	b.Reconcile(ctx)

	jobs, _ := b.Jobs(ctx)
	if left, _ := b.settles(ctx); len(left) != 0 || len(jobs) != 0 {
		t.Errorf("settles %+v, jobs %+v", left, jobs)
	}

	if e := pending(t, b); len(e) != 1 || e[0].Body.Print.Grams != 10 {
		t.Errorf("queued %+v", e)
	}
}
