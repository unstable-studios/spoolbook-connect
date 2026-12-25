package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/busapi"
	"github.com/prusa3d/prusa-connect/sdk/event"
	"github.com/prusa3d/prusa-connect/sdk/routesapi"

	"github.com/unstable-studios/spoolbook-connect/internal/bridge"
	"github.com/unstable-studios/spoolbook-connect/internal/connect"
	"github.com/unstable-studios/spoolbook-connect/pkg/bridgekit"
)

// restarting is Materials down until up. Connect answers for it at once.
type restarting struct{ up time.Time }

func (r restarting) Call(context.Context, routesapi.CallParams) (routesapi.Response, error) {
	if time.Now().Before(r.up) {
		return routesapi.Response{}, routesapi.ErrCallUnavailable
	}

	return routesapi.Response{Status: 200, Body: []byte(`{"tools":[{"device_id":"p1","tool_id":"0","spool_id":1,"remaining_weight_g":800}]}`)}, nil
}

// A print starts while Materials is down for 8 minutes. The start is tried
// until it is back, less and less often, and the print is recorded.
func TestStartIsRecordedAfterAnOutage(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		log := slog.New(slog.NewTextHandler(io.Discard, nil))
		kv := bridgekit.NewMemKV()
		b := bridge.New(kv, connect.Materials{Caller: restarting{time.Now().Add(8 * time.Minute)}}, log, time.Now)

		data, _ := json.Marshal(event.JobStarted{JobID: "j1"})
		start, _ := json.Marshal(event.Envelope{ID: "1", Type: event.TypeDeviceJobStarted, Subject: "device:p1", Time: time.Now(), Data: data})

		ctx, stop := context.WithCancel(t.Context())
		defer stop()

		opened := 0
		follow(ctx, func(ctx context.Context, p busapi.SubscribeParams, onWindow func(busapi.Window) error) error {
			if p.Resume != "" {
				stop()
				return ctx.Err()
			}

			opened++

			return onWindow(busapi.Window{Cursor: "c1", Events: []json.RawMessage{start}})
		}, &connect.Dispatcher{Handler: b, KV: kv, Log: log}, log)

		if jobs, err := b.Jobs(t.Context()); err != nil || len(jobs) != 1 || len(jobs[0].Tools) != 1 {
			t.Errorf("jobs %+v, %v", jobs, err)
		}

		// 1+2+4+8+16+32 s, then every minute
		if opened != 14 {
			t.Errorf("opened the stream %d times", opened)
		}
	})
}
