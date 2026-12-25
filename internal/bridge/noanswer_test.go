package bridge

import (
	"context"
	"testing"
	"time"

	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

// silent is Connect and Materials, where the next calls of each name in fails
// get no answer in time.
type silent struct {
	*fakeMaterials
	current *DeviceJob
	last    *DeviceJob
	fails   map[string]int
	asked   map[string]int
}

func (s *silent) ask(ctx context.Context, call string) error {
	s.asked[call]++
	if err := ctx.Err(); err != nil {
		return err
	}

	if s.fails[call] == 0 {
		return nil
	}

	s.fails[call]--

	return context.DeadlineExceeded
}

func (s *silent) Tools(ctx context.Context, device string) ([]Tool, error) {
	if err := s.ask(ctx, "tools"); err != nil {
		return nil, err
	}

	return s.fakeMaterials.Tools(ctx, device)
}

func (s *silent) Spool(ctx context.Context, n int64) (MaterialsSpool, error) {
	if err := s.ask(ctx, "spool"); err != nil {
		return MaterialsSpool{}, err
	}

	return s.fakeMaterials.Spool(ctx, n)
}

func (s *silent) Jobs(ctx context.Context, _ string) (current, last *DeviceJob, err error) {
	if err := s.ask(ctx, "jobs"); err != nil {
		return nil, nil, err
	}

	return s.current, s.last, nil
}

// setupSilent is a bridge with spool 1 on printer p1's tool 0, and more, in
// print j1.
func setupSilent(t *testing.T, more ...Tool) (*Bridge, *silent, *clock) {
	t.Helper()

	b, m, c, _ := setup(t)
	started := c.now()
	s := &silent{fakeMaterials: m, current: &DeviceJob{ID: "j1", Started: started}, asked: map[string]int{}}
	b.Materials, b.Devices = s, s
	m.tools["p1"] = []Tool{{ToolID: "0", SpoolID: id(1), Remaining: 800}}
	m.tools["p1"] = append(m.tools["p1"], more...)

	if err := b.OnJobStarted(t.Context(), "p1", JobStarted{JobID: "j1", Started: started}); err != nil {
		t.Fatal(err)
	}

	return b, s, c
}

// Connect or Materials gives no answer while a print is open: what its spool
// reports is held back, and goes with the print, once.
func TestHeldBackWithoutAnAnswer(t *testing.T) {
	t.Parallel()

	for name, fails := range map[string]map[string]int{
		"Connect":   {"jobs": 1},
		"Materials": {"tools": 1},
		"both":      {"jobs": 1, "tools": 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			b, s, _ := setupSilent(t)
			ctx := t.Context()
			s.fails = fails

			if err := b.OnSpool(ctx, SpoolEvent{SpoolID: 1, Remaining: 790}, time.Time{}); err != nil {
				t.Fatal(err)
			}

			if e := pending(t, b); len(e) != 0 {
				t.Fatalf("queued %+v while it prints", e)
			}

			s.tools["p1"] = []Tool{{ToolID: "0", SpoolID: id(1), Remaining: 790}}
			s.spools[1] = MaterialsSpool{ID: 1, Remaining: 790}
			if err := settled(b, ctx, "p1", JobSettled{JobID: "j1", Outcome: Finished}); err != nil {
				t.Fatal(err)
			}

			if e := pending(t, b); len(e) != 1 || *e[0].Body.Remaining != 790 || e[0].Body.Print.Grams != 10 {
				t.Fatalf("queued %+v", e)
			}
		})
	}
}

// Connect doesn't answer, but the spool is off the tool: its print doesn't
// use it any more, so the amount goes.
func TestSpoolOffItsToolGoesWithoutConnect(t *testing.T) {
	t.Parallel()

	b, s, _ := setupSilent(t)
	s.fails = map[string]int{"jobs": 1}
	s.tools["p1"] = []Tool{{ToolID: "0", SpoolID: id(2), Remaining: 300}}

	_ = b.OnSpool(t.Context(), SpoolEvent{SpoolID: 1, Remaining: 790}, time.Time{})
	if e := pending(t, b); len(e) != 1 || *e[0].Body.Remaining != 790 {
		t.Fatalf("queued %+v", e)
	}
}

// Every tool of a print reports: only the first waits for an answer that
// doesn't come, and failedFor later it is asked for again.
func TestNoAnswerIsRemembered(t *testing.T) {
	t.Parallel()

	b, s, c := setupSilent(t)
	s.fails = map[string]int{"jobs": 1, "tools": 1}
	s.asked = map[string]int{}

	for range 5 {
		if printing, _ := b.printing(t.Context(), 1); !printing {
			t.Error("not printing")
		}
	}

	if s.asked["jobs"] != 1 || s.asked["tools"] != 1 {
		t.Errorf("asked %v at once", s.asked)
	}

	c.advance(failedFor)
	_, _ = b.printing(t.Context(), 1)
	if s.asked["jobs"] != 2 || s.asked["tools"] != 2 {
		t.Errorf("asked %v after %v", s.asked, failedFor)
	}
}

// A read the module's stop ended says nothing of the printer.
func TestStoppedReadIsNotRemembered(t *testing.T) {
	t.Parallel()

	b, s, _ := setupSilent(t)
	stopped, stop := context.WithCancel(t.Context())
	stop()
	_, _ = b.cachedTools(stopped, "p1")

	if tools, err := b.cachedTools(t.Context(), "p1"); err != nil || len(tools) != 1 {
		t.Errorf("tools = %+v, %v, asked %v", tools, err, s.asked)
	}
}

// A settle tries again after a read without an answer, and records its print
// once. A spool taken off its tool is read on its own.
func TestSettleGoesOnWithoutAnAnswer(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		on    *int64
		fails map[string]int
		grams float64
	}{
		"the tools":            {id(1), map[string]int{"tools": 1}, 10},
		"a spool off its tool": {nil, map[string]int{"spool": 1}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			b, s, c := setupSilent(t)
			s.tools["p1"] = []Tool{{ToolID: "0", SpoolID: tc.on, Remaining: 790}}
			s.spools[1] = MaterialsSpool{ID: 1, Remaining: 790}
			s.fails = tc.fails
			ended := c.now()
			_ = settled(b, t.Context(), "p1", JobSettled{JobID: "j1", Outcome: Finished, Ended: ended})

			e := pending(t, b)
			if len(e) != 1 || *e[0].Body.Remaining != 790 || e[0].Body.Print.Grams != tc.grams || e[0].Body.Print.At != spoolbook.Stamp(ended) {
				t.Fatalf("queued %+v", e)
			}

			if s, _ := b.settles(t.Context()); len(s) != 0 {
				t.Errorf("settles %+v", s)
			}
		})
	}
}
