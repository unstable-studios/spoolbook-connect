package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"sync"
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

func (r restarting) Call(_ context.Context, p routesapi.CallParams) (routesapi.Response, error) {
	if time.Now().Before(r.up) {
		return routesapi.Response{}, routesapi.ErrCallUnavailable
	}

	var tools []bridge.Tool
	for i := range 8 {
		tools = append(tools, bridge.Tool{DeviceID: fmt.Sprint("p", i), ToolID: "0", SpoolID: new(int64(i + 1)), Remaining: 800})
	}

	body, err := json.Marshal(map[string]any{"tools": tools})

	return routesapi.Response{Status: 200, Body: body}, err
}

// host is Connect's event stream, with what it drops: a printer's log holds
// its last 32 lasting events, of any type, and one that lost any past the
// cursor isn't replayed at all, nor is one the cursor doesn't name. An open
// subscription has a queue, of the types it asked for, and past its limit
// that is emptied. (internal/transport/stream of v0.1.0-beta.3)
type host struct {
	limit  int
	mu     sync.Mutex
	logs   map[string][]json.RawMessage
	queue  []json.RawMessage
	resync bool
	opened int
}

func (h *host) publish(printer, kind string, data any) {
	h.mu.Lock()
	defer h.mu.Unlock()

	raw, _ := json.Marshal(data)
	env, _ := json.Marshal(event.Envelope{
		ID: fmt.Sprint(printer, len(h.logs[printer])), Type: kind, Subject: "device:" + printer, Time: time.Now(), Data: raw,
	})
	h.logs[printer] = append(h.logs[printer], env)

	if h.opened == 0 || !slices.Contains(connect.Types, kind) {
		return
	}

	h.queue = append(h.queue, env)

	size := 0
	for _, e := range h.queue {
		size += len(e)
	}

	if size > h.limit {
		h.queue, h.resync = nil, true
	}
}

func (h *host) subscribe(ctx context.Context, p busapi.SubscribeParams, onWindow func(busapi.Window) error) error {
	h.replay(p.Resume)

	for ctx.Err() == nil {
		time.Sleep(200 * time.Millisecond)

		if w, ok := h.window(); ok {
			if err := onWindow(w); err != nil {
				return err
			}
		}
	}

	return ctx.Err()
}

func (h *host) replay(cursor string) {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.opened++
	h.queue, h.resync = nil, false

	from := map[string]int{}
	_ = json.Unmarshal([]byte(cursor), &from)

	for printer, log := range h.logs {
		after, named := from[printer]
		if !named {
			continue
		}

		if after < len(log)-32 {
			h.resync = true
			continue
		}

		for _, raw := range log[after:] {
			var env event.Envelope
			if _ = json.Unmarshal(raw, &env); slices.Contains(connect.Types, env.Type) {
				h.queue = append(h.queue, raw)
			}
		}
	}
}

func (h *host) window() (busapi.Window, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()

	at := map[string]int{}
	for printer, log := range h.logs {
		at[printer] = len(log)
	}

	cursor, _ := json.Marshal(at)
	w := busapi.Window{Events: h.queue, Resync: h.resync, Cursor: string(cursor)}
	h.queue, h.resync = nil, false

	return w, len(w.Events) > 0 || w.Resync
}

// 8 printers start a print, one a minute, while Materials is down for 8
// minutes, and each sends more events than Connect keeps. Every start waits for
// it on the one subscription, and is recorded.
func TestStartsAreRecordedAfterAnOutage(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		limit int
		// prints are the open ones at the end
		prints int
	}{
		"queued": {1 << 20, 8},
		// what Connect dropped is lost, but the start tried again meanwhile
		// isn't, nor what comes after
		"past Connect's queue": {1500, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				log := slog.New(slog.NewTextHandler(io.Discard, nil))
				kv := bridgekit.NewMemKV()
				b := bridge.New(kv, connect.Materials{Caller: restarting{time.Now().Add(8 * time.Minute)}}, log, time.Now)

				h := &host{limit: tc.limit, logs: map[string][]json.RawMessage{}}
				ctx, stop := context.WithCancel(t.Context())
				done := make(chan struct{})

				go func() {
					defer close(done)
					follow(ctx, h.subscribe, &connect.Dispatcher{Handler: b, KV: kv, Log: log}, log)
				}()

				start := func(printer string) {
					h.publish(printer, event.TypeDeviceJobStarted, event.JobStarted{JobID: "j" + printer, Started: time.Now()})
					for range 40 {
						h.publish(printer, "com.prusa.connect.device.state", map[string]any{})
					}
				}

				last := 8
				if tc.prints < 8 {
					last = 7
				}

				time.Sleep(time.Second)
				synctest.Wait()
				for i := range last {
					start(fmt.Sprint("p", i))
					time.Sleep(time.Minute)
					synctest.Wait()
				}

				time.Sleep(5 * time.Minute)
				synctest.Wait()
				if last == 7 {
					start("p7")
					time.Sleep(time.Second)
					synctest.Wait()
				}

				stop()
				<-done

				jobs, err := b.Jobs(t.Context())
				got := map[string]bool{}
				for _, j := range jobs {
					got[j.DeviceID] = len(j.Tools) == 1
				}

				if err != nil || len(got) < tc.prints || !got["p0"] || !got["p7"] || h.opened != 1 {
					t.Errorf("recorded %v, %v, subscribed %d times", slices.Sorted(maps.Keys(got)), err, h.opened)
				}
			})
		})
	}
}
