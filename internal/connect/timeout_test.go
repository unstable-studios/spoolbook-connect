package connect

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/busapi"
	"github.com/prusa3d/prusa-connect/sdk/deviceapi"
	"github.com/prusa3d/prusa-connect/sdk/event"
	"github.com/prusa3d/prusa-connect/sdk/routesapi"

	"github.com/unstable-studios/spoolbook-connect/internal/bridge"
	"github.com/unstable-studios/spoolbook-connect/pkg/bridgekit"
	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

// slow is a host that answers each call after a while, or never.
type slow struct {
	answers *fakeCaller
	// takes is how long a call takes, never for none
	takes time.Duration
	never bool
}

func (s *slow) wait(ctx context.Context) error {
	if s.never {
		<-ctx.Done()
		return ctx.Err()
	}

	select {
	case <-time.After(s.takes):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *slow) Call(ctx context.Context, p routesapi.CallParams) (routesapi.Response, error) {
	if err := s.wait(ctx); err != nil {
		return routesapi.Response{}, err
	}

	return s.answers.Call(ctx, p)
}

func (s *slow) Jobs(ctx context.Context, _ deviceapi.JobsParams) (deviceapi.Jobs, error) {
	return deviceapi.Jobs{}, s.wait(ctx)
}

func (s *slow) Get(ctx context.Context, _ deviceapi.GetParams) (deviceapi.Device, error) {
	return deviceapi.Device{Name: "XL"}, s.wait(ctx)
}

func TestCallsEndWithoutAnAnswer(t *testing.T) {
	t.Parallel()

	host := &slow{never: true}
	for name, call := range map[string]func(context.Context) error{
		"tools": func(ctx context.Context) error { _, err := (Materials{Caller: host}).Tools(ctx, "p1"); return err },
		"spool": func(ctx context.Context) error { _, err := (Materials{Caller: host}).Spool(ctx, 1); return err },
		"jobs":  func(ctx context.Context) error { _, _, err := (Devices{Fleet: host}).Jobs(ctx, "p1"); return err },
		"name":  func(ctx context.Context) error { _, err := (Devices{Fleet: host}).Name(ctx, "p1"); return err },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				if err := call(t.Context()); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != bridge.CallTimeout {
					t.Errorf("%v after %v", err, time.Since(start))
				}

				// a stop doesn't wait for that
				ctx, stop := context.WithCancel(t.Context())
				time.AfterFunc(time.Second, stop)
				start = time.Now()
				if err := call(ctx); !errors.Is(err, context.Canceled) || time.Since(start) != time.Second {
					t.Errorf("stopped: %v after %v", err, time.Since(start))
				}
			})
		})
	}
}

// Each page has the whole time, not the walk.
func TestTimeoutIsPerPage(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		host := &slow{takes: bridge.CallTimeout - time.Second, answers: &fakeCaller{
			spools: [][]bridge.MaterialsSpool{{{ID: 1}}, {{ID: 2}}, {{ID: 3, Remaining: 640}}},
		}}

		if s, err := (Materials{Caller: host}).Spool(t.Context(), 3); err != nil || s.Remaining != 640 {
			t.Errorf("spool = %+v, %v", s, err)
		}
	})
}

// Connect and Materials never answer while a print is open: its spool's event
// ends all the same, and the stream goes on to the next.
func TestStreamGoesOnWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		host := &slow{answers: &fakeCaller{tools: [][]bridge.Tool{{{DeviceID: "p1", ToolID: "0", SpoolID: ptr(1), Remaining: 800}}}}}
		kv := bridgekit.NewMemKV()
		b := bridge.New(kv, Materials{Caller: host}, quiet, time.Now)
		b.Devices = Devices{Fleet: host}
		for n, s := range map[int64]string{1: "s1", 2: "s2"} {
			_ = b.Links.Put(ctx, bridgekit.Link{OutsideSpool: n, Spool: spoolbook.Spool{Brand: "prusament", Filament: "pla", Spool: s}})
		}

		if err := b.OnJobStarted(ctx, "p1", bridge.JobStarted{JobID: "j1"}); err != nil {
			t.Fatal(err)
		}

		host.never = true
		d := &Dispatcher{Handler: b, KV: kv, Log: quiet}
		start := time.Now()
		if err := d.Window(ctx, busapi.Window{Cursor: "c1", Events: []json.RawMessage{
			envelope(t, "1", TypeMaterialsSpool, "sink:materials", map[string]any{"spool_id": 1, "remaining_weight_g": 790}),
			envelope(t, "2", TypeMaterialsSpool, "sink:materials", map[string]any{"spool_id": 1, "remaining_weight_g": 789}),
			envelope(t, "3", TypeMaterialsSpool, "sink:materials", map[string]any{"spool_id": 2, "remaining_weight_g": 300}),
			envelope(t, "4", event.TypeDeviceJobSettled, "device:p2", event.JobSettled{JobID: "k1"}),
		}}); err != nil || cursor(d) != "c1" {
			t.Fatalf("window: %v, cursor %q", err, cursor(d))
		}

		// one wait each for Connect and Materials, not one per event
		if waited := time.Since(start); waited != 2*bridge.CallTimeout {
			t.Errorf("waited %v", waited)
		}

		e, _ := b.Outbox.Pending(ctx)
		if len(e) != 1 || e[0].Spool.Spool != "s2" {
			t.Fatalf("queued %+v", e)
		}
	})
}
