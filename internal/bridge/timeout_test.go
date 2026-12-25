package bridge

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

// hung is Connect and Materials, where the next calls of each name in stuck
// never answer: they end with their context.
type hung struct {
	*fakeMaterials
	current *DeviceJob
	stuck   map[string]int
}

func (h *hung) wait(ctx context.Context, call string) error {
	if h.stuck[call] == 0 {
		return nil
	}

	h.stuck[call]--
	<-ctx.Done()

	return ctx.Err()
}

func (h *hung) Tools(ctx context.Context, device string) ([]Tool, error) {
	if err := h.wait(ctx, "tools"); err != nil {
		return nil, err
	}

	return h.fakeMaterials.Tools(ctx, device)
}

func (h *hung) Spool(ctx context.Context, n int64) (MaterialsSpool, error) {
	if err := h.wait(ctx, "spool"); err != nil {
		return MaterialsSpool{}, err
	}

	return h.fakeMaterials.Spool(ctx, n)
}

func (h *hung) Jobs(ctx context.Context, _ string) (current, last *DeviceJob, err error) {
	return h.current, nil, h.wait(ctx, "jobs")
}

func (h *hung) Name(ctx context.Context, _ string) (string, error) {
	return "XL", h.wait(ctx, "name")
}

// setupHung is a bridge with spool 1 on printer p1's tool 0, in print j1.
func setupHung(t *testing.T) (*Bridge, *hung) {
	t.Helper()

	b, m, c, _ := setup(t)
	started := c.now()
	h := &hung{fakeMaterials: m, current: &DeviceJob{ID: "j1", Started: started}}
	b.Materials, b.Devices, b.Names = h, h, h
	m.tools["p1"] = []Tool{{ToolID: "0", SpoolID: id(1), Remaining: 800}}

	if err := b.OnJobStarted(t.Context(), "p1", JobStarted{JobID: "j1", Started: started}); err != nil {
		t.Fatal(err)
	}

	return b, h
}

// Connect or Materials never answers while a print is open: its spool's event
// ends all the same, the next one gets its turn, and what was held back goes
// with the print, once.
func TestSpoolEventEndsWithoutAnAnswer(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		stuck map[string]int
		waits time.Duration
	}{
		"Connect":   {map[string]int{"jobs": 1}, callTimeout},
		"Materials": {map[string]int{"tools": 1}, callTimeout},
		"both":      {map[string]int{"jobs": 1, "tools": 1}, 2 * callTimeout},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				b, h := setupHung(t)
				ctx := t.Context()
				h.stuck = tc.stuck

				start := time.Now()
				if err := b.OnSpool(ctx, SpoolEvent{SpoolID: 1, Remaining: 790}, time.Time{}); err != nil {
					t.Fatal(err)
				}

				if waited := time.Since(start); waited != tc.waits {
					t.Errorf("waited %v, want %v", waited, tc.waits)
				}

				if e := pending(t, b); len(e) != 0 {
					t.Fatalf("queued %+v while it prints", e)
				}

				// another spool, on no print
				_ = b.OnSpool(ctx, SpoolEvent{SpoolID: 2, Remaining: 300}, time.Time{})
				if e := pending(t, b); len(e) != 1 || e[0].Spool != linkTo("s2") {
					t.Fatalf("queued %+v", e)
				}

				h.tools["p1"] = []Tool{{ToolID: "0", SpoolID: id(1), Remaining: 790}}
				h.spools[1] = MaterialsSpool{ID: 1, Remaining: 790}
				if err := settled(b, ctx, "p1", JobSettled{JobID: "j1", Outcome: Finished}); err != nil {
					t.Fatal(err)
				}

				e := pending(t, b)
				if len(e) != 2 || e[1].Spool != linkTo("s1") || *e[1].Body.Remaining != 790 || e[1].Body.Print.Grams != 10 {
					t.Fatalf("queued %+v", e)
				}
			})
		})
	}
}

// Connect doesn't answer, but the spool is off the tool: nothing would send
// the amount later, so it goes.
func TestSpoolOffItsToolGoesWithoutConnect(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b, h := setupHung(t)
		h.stuck = map[string]int{"jobs": 1}
		h.tools["p1"] = []Tool{{ToolID: "0", SpoolID: id(2), Remaining: 300}}

		_ = b.OnSpool(t.Context(), SpoolEvent{SpoolID: 1, Remaining: 790}, time.Time{})
		if e := pending(t, b); len(e) != 1 || *e[0].Body.Remaining != 790 {
			t.Fatalf("queued %+v", e)
		}
	})
}

// Stopping the module doesn't wait for the timeout, and the print is kept for
// the next start.
func TestStopEndsAnUnansweredCall(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b, h := setupHung(t)
		h.stuck = map[string]int{"jobs": 1, "tools": 1}

		ctx, stop := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, stop)

		start := time.Now()
		_ = b.OnSpool(ctx, SpoolEvent{SpoolID: 1, Remaining: 790}, time.Time{})
		if waited := time.Since(start); waited != time.Second {
			t.Errorf("waited %v after a stop at 1 s", waited)
		}

		if jobs, _ := b.Jobs(t.Context()); len(jobs) != 1 || len(pending(t, b)) != 0 {
			t.Errorf("jobs %+v, queued %+v", jobs, pending(t, b))
		}
	})
}

// The other calls the event stream waits for.
func TestStreamGoesOnWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		b, h := setupHung(t)
		ctx := t.Context()
		h.stuck = map[string]int{"tools": 2, "name": 1}

		// tried again by the dispatcher
		if err := b.OnJobStarted(ctx, "p2", JobStarted{JobID: "k1"}); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("start: %v", err)
		}

		if err := b.OnTool(ctx, ToolEvent{DeviceID: "p1", ToolID: "0", SpoolID: id(1)}, time.Time{}); err != nil {
			t.Error(err)
		}

		if e := pending(t, b); len(e) != 1 || e[0].Body.Loaded == nil || e[0].Body.Loaded.Name != "" {
			t.Errorf("queued %+v", e)
		}

		if err := b.Resync(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("resync: %v", err)
		}
	})
}

// A settle tries again after a read without an answer, and records its print
// once; without one to its last look, it still ends.
func TestSettleGoesOnWithoutAnAnswer(t *testing.T) {
	t.Parallel()

	for _, call := range []string{"tools", "spool"} {
		t.Run(call, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				b, h := setupHung(t)
				h.tools["p1"] = []Tool{{ToolID: "0", SpoolID: id(1), Remaining: 790}}
				h.spools[1] = MaterialsSpool{ID: 1, Remaining: 790}
				h.stuck = map[string]int{call: 1}
				ended := b.Now()
				_ = settled(b, t.Context(), "p1", JobSettled{JobID: "j1", Outcome: Finished, Ended: ended})

				e := pending(t, b)
				if len(e) != 1 || e[0].Body.Print.Grams != 10 || e[0].Body.Print.At != spoolbook.Stamp(ended) {
					t.Fatalf("queued %+v", e)
				}

				if s, _ := b.settles(t.Context()); len(s) != 0 {
					t.Errorf("settles %+v", s)
				}
			})
		})
	}
}
