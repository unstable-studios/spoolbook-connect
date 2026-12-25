package connect

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/busapi"
	"github.com/prusa3d/prusa-connect/sdk/event"
	"github.com/prusa3d/prusa-connect/sdk/stateapi"

	"github.com/unstable-studios/spoolbook-connect/internal/bridge"
	"github.com/unstable-studios/spoolbook-connect/pkg/bridgekit"
)

// Types is what the module subscribes to.
var Types = []string{event.TypeDeviceJobStarted, event.TypeDeviceJobSettled, TypeMaterialsSpool, TypeMaterialsTool}

// Handler is what the events go to (bridge.Bridge).
type Handler interface {
	OnSpool(ctx context.Context, ev bridge.SpoolEvent, at time.Time) error
	OnTool(ctx context.Context, ev bridge.ToolEvent, at time.Time) error
	// Resync reads what the stream may have missed, after it lost its place.
	Resync(ctx context.Context) error
	OnJobStarted(ctx context.Context, deviceID string, ev bridge.JobStarted) error
	OnJobSettled(ctx context.Context, deviceID string, ev bridge.JobSettled) error
}

const cursorKey = "cursor"

// An event that fails is tried again until RetryFor after it happened, but for
// RetryAtLeast in any case, as after a restart it can be old already. Then it
// is skipped. A Materials that crashed is back well before that: Connect starts
// it again after 1 s, doubled each time.
//
// The subscription stays open meanwhile. Connect sets no time for reading a
// window and queues what comes behind it, up to 1 MB of the types in Types
// (internal/transport/stream/hub.go, defaultEventBytes, v0.1.0-beta.3), which
// is over a thousand events. Past that it drops the whole queue and says so
// (Window.Resync). Subscribing again would lose far more: Connect replays
// nothing of a printer that had over 32 lasting events or 32 KB since the
// cursor, of any type, nor of one the cursor doesn't name.
//
// What waits is late, though, and a start's weights are read as it is handled:
// so much filament is missing from its print.
const (
	RetryFor     = 10 * time.Minute
	RetryAtLeast = 2 * time.Minute
	// RefusedFor is for an event answered with a no, which isn't about to
	// change.
	RefusedFor = 30 * time.Second
	// RetryBriefly is for one that fails while an outage lasts that another
	// was given up on in. 8 starts in one hold the stream for RetryFor and 7
	// times this, 10 min 35 s, where each read fails at once, as with Materials
	// down. A read that hangs is waited for past that, for 10 s by Connect or
	// 30 s here (bridge.CallTimeout): about 11 to 14 minutes. And for a full
	// store, which only the outbox can empty.
	RetryBriefly = 5 * time.Second
)

// Dispatcher hands each window's events to the bridge and keeps the cursor,
// so a restart resumes where it stopped.
type Dispatcher struct {
	Handler Handler
	KV      bridgekit.KV
	Log     *slog.Logger

	// down is the types of the events given up on since one of them last
	// worked, and downAt when the latest was.
	down   map[string]bool
	downAt time.Time
}

// broken says err is of one record, and the same the next time: it doesn't
// parse, or the store won't take it as it is.
func broken(err error) bool {
	return errors.Is(err, bridgekit.ErrUnreadable) || errors.Is(err, stateapi.ErrKey) || errors.Is(err, stateapi.ErrValueTooLarge)
}

// giveUpAt is when an event that failed with err is skipped. first is when it
// first failed, and refused when it was first answered with a no.
func (d *Dispatcher) giveUpAt(first, refused, happened time.Time, err error) time.Time {
	switch {
	case broken(err):
		return first
	case len(d.down) > 0, errors.Is(err, stateapi.ErrNamespaceFull):
		return first.Add(RetryBriefly)
	case errors.Is(err, errRefused):
		return refused.Add(RefusedFor)
	}

	least := first.Add(RetryAtLeast)
	if happened.IsZero() || happened.After(first) {
		happened = first
	}

	if at := happened.Add(RetryFor); at.After(least) {
		return at
	}

	return least
}

// deliver hands one event on, again and again until it works or is given up
// on. Its error is ctx ending: the event is read again after the restart.
func (d *Dispatcher) deliver(ctx context.Context, env event.Envelope) error {
	first := time.Now()

	var refused time.Time
	for wait := time.Second; ; wait = min(2*wait, time.Minute) {
		err := d.handle(ctx, env)
		if err == nil {
			d.worked(env)
			return nil
		}

		// the module stopping says nothing of the event
		if ctx.Err() != nil {
			return fmt.Errorf("%s %s: %w", env.Type, env.ID, err)
		}

		now := time.Now()
		if refused.IsZero() && errors.Is(err, errRefused) {
			refused = now
		}

		left := d.giveUpAt(first, refused, env.Time, err).Sub(now)
		if left <= 0 {
			d.Log.Error("an event kept failing; skipped", append(about(env), "error", err)...)
			d.gaveUp(env, err)

			return nil
		}

		if wait == time.Second {
			d.Log.Warn("an event failed; trying again, and later ones wait",
				append(about(env), "for up to", left.Round(time.Second).String(), "error", err)...)
		}

		select {
		case <-time.After(min(wait, left)):
		case <-ctx.Done():
			return fmt.Errorf("%s %s: %w", env.Type, env.ID, ctx.Err())
		}
	}
}

// gaveUp notes the outage an event was given up on in. A broken record or a
// full store is none: that is over with the event, or has its own short wait.
func (d *Dispatcher) gaveUp(env event.Envelope, err error) {
	if broken(err) || errors.Is(err, stateapi.ErrNamespaceFull) {
		return
	}

	if d.down == nil {
		d.down = map[string]bool{}
	}

	d.down[env.Type] = true
	d.downAt = time.Now()
}

// worked ends an outage once an event works that needs what was down: one of a
// type that was given up on, or one Materials sent since. Another says nothing:
// a settle only needs the store.
func (d *Dispatcher) worked(env event.Envelope) {
	materials := env.Type == TypeMaterialsSpool || env.Type == TypeMaterialsTool
	if d.down[env.Type] || materials && env.Time.After(d.downAt) {
		d.down = nil
	}
}

// about is what the log says of an event, with its print, if it is of one: a
// print whose start or settle is skipped isn't recorded.
func about(env event.Envelope) []any {
	out := []any{"type", env.Type, "id", env.ID, "of", env.Subject}

	var job struct {
		ID   string `json:"job_id"`
		Name string `json:"display_name"`
		Path string `json:"path"`
	}
	if json.Unmarshal(env.Data, &job) == nil && job.ID != "" {
		out = append(out, "job", job.ID, "print", cmp.Or(job.Name, job.Path))
	}

	return out
}

// Cursor is where the last subscription stopped, empty for none. An error
// means the store didn't answer: subscribing from the head then would skip
// what was missed.
func (d *Dispatcher) Cursor(ctx context.Context) (string, error) {
	raw, err := d.KV.Get(ctx, cursorKey)
	if errors.Is(err, bridgekit.ErrNotFound) {
		return "", nil
	}

	return string(raw), err
}

// Window handles one window. A failing event is tried again in here (deliver).
// Its error is ctx ending, and leaves the cursor, so the window is read again.
func (d *Dispatcher) Window(ctx context.Context, w busapi.Window) error {
	if w.Resync {
		d.Log.Warn("the event stream lost its place; prints in that gap aren't recorded")
	}

	for _, raw := range w.Events {
		var env event.Envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			d.Log.Warn("unreadable event; skipped", "error", err)
			continue
		}

		if err := d.deliver(ctx, env); err != nil {
			return err
		}
	}

	// after the window's events, which are older: the tools are read again,
	// as Materials asks. A failure waits for the next tool event rather than
	// holding the stream.
	if w.Resync {
		if err := d.Handler.Resync(ctx); err != nil {
			d.Log.Warn("could not read the tools again after the gap", "error", err)
		}
	}

	if w.Cursor != "" {
		if err := d.KV.Put(ctx, cursorKey, []byte(w.Cursor)); err != nil {
			d.Log.Warn("could not keep the event cursor", "error", err)
		}
	}

	return nil
}

var errNotADevice = errors.New("the event names no printer")

func deviceOf(env event.Envelope) (string, error) {
	origin, err := event.ParseOrigin(env.Subject)
	if err != nil {
		if _, o, srcErr := event.ParseSourceURN(env.Source); srcErr == nil {
			origin, err = o, nil
		}
	}

	if err != nil || origin.Kind() != event.KindDevice || origin.ID() == "" {
		return "", errNotADevice
	}

	return origin.ID(), nil
}

func (d *Dispatcher) handle(ctx context.Context, env event.Envelope) error {
	switch env.Type {
	case TypeMaterialsSpool:
		var ev bridge.SpoolEvent
		if err := json.Unmarshal(env.Data, &ev); err != nil {
			d.Log.Warn("unreadable spool event; skipped", "error", err)
			return nil
		}

		return d.Handler.OnSpool(ctx, ev, env.Time)

	case TypeMaterialsTool:
		var ev bridge.ToolEvent
		if err := json.Unmarshal(env.Data, &ev); err != nil {
			d.Log.Warn("unreadable tool event; skipped", "error", err)
			return nil
		}

		if ev.DeviceID == "" || ev.ToolID == "" {
			d.Log.Warn("tool event without a printer or tool; skipped", "id", env.ID)
			return nil
		}

		return d.Handler.OnTool(ctx, ev, env.Time)

	case event.TypeDeviceJobStarted:
		device, err := deviceOf(env)
		if err != nil {
			d.Log.Warn("job.started without a printer; skipped", "id", env.ID)
			return nil
		}

		var ev bridge.JobStarted
		if err := json.Unmarshal(env.Data, &ev); err != nil {
			d.Log.Warn("unreadable job.started; skipped", "error", err)
			return nil
		}

		if ev.JobID == "" {
			d.Log.Warn("job.started without a job; skipped", "id", env.ID)
			return nil
		}

		return d.Handler.OnJobStarted(ctx, device, ev)

	case event.TypeDeviceJobSettled:
		device, err := deviceOf(env)
		if err != nil {
			d.Log.Warn("job.settled without a printer; skipped", "id", env.ID)
			return nil
		}

		var ev bridge.JobSettled
		if err := json.Unmarshal(env.Data, &ev); err != nil {
			d.Log.Warn("unreadable job.settled; skipped", "error", err)
			return nil
		}

		return d.Handler.OnJobSettled(ctx, device, ev)
	}

	return nil
}
