package connect

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/busapi"
	"github.com/prusa3d/prusa-connect/sdk/event"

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
// is skipped. Everything behind it waits: other printers' starts, whose
// weights are read late then, and so short. What waits comes from Connect,
// which replays only the last 32 events, or 32 KB, of each printer and of
// Materials (internal/transport/stream/hub.go, v0.1.0-beta.3): a much longer
// wait would lose prints of its own. A Materials that crashed is back well
// before that, as Connect starts it again after 1 s, doubled each time.
//
// One that was answered, with a no, is tried for RefusedFor only: that isn't
// about to change.
const (
	RetryFor     = 10 * time.Minute
	RetryAtLeast = 2 * time.Minute
	RefusedFor   = 30 * time.Second
)

// Dispatcher hands each window's events to the bridge and keeps the cursor,
// so a restart resumes where it stopped.
type Dispatcher struct {
	Handler Handler
	KV      bridgekit.KV
	Log     *slog.Logger

	// failing is when each event now failing first did
	failing map[string]time.Time
}

// giveUpAt is when an event that failed with err is skipped.
func (d *Dispatcher) giveUpAt(key string, happened time.Time, err error) time.Time {
	first, ok := d.failing[key]
	if !ok {
		first = time.Now()
		d.failing[key] = first
	}

	if errors.Is(err, errRefused) {
		return first.Add(RefusedFor)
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

// skipped is what the log says of an event given up on, with its print, if it
// is of one: that print isn't recorded.
func skipped(env event.Envelope) []any {
	about := []any{"type", env.Type, "id", env.ID, "of", env.Subject}

	var job struct {
		ID   string `json:"job_id"`
		Name string `json:"display_name"`
		Path string `json:"path"`
	}
	if json.Unmarshal(env.Data, &job) == nil && job.ID != "" {
		about = append(about, "job", job.ID, "print", cmp.Or(job.Name, job.Path))
	}

	return about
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

// Window handles one window. An error ends the subscription without moving
// the cursor, so the window is read again; an event that keeps failing is
// skipped in the end (RetryFor).
func (d *Dispatcher) Window(ctx context.Context, w busapi.Window) error {
	if d.failing == nil {
		d.failing = map[string]time.Time{}
	}

	if w.Resync {
		d.Log.Warn("the event stream lost its place; prints in that gap aren't recorded")
	}

	for _, raw := range w.Events {
		var env event.Envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			d.Log.Warn("unreadable event; skipped", "error", err)
			continue
		}

		// an event without an id is told apart by its bytes
		key := env.Source + "\x00" + env.ID
		if env.ID == "" {
			sum := sha256.Sum256(raw)
			key = hex.EncodeToString(sum[:])
		}

		if err := d.handle(ctx, env); err != nil {
			// the module stopping says nothing of the event
			if ctx.Err() != nil || time.Now().Before(d.giveUpAt(key, env.Time, err)) {
				return fmt.Errorf("%s %s: %w", env.Type, env.ID, err)
			}

			d.Log.Error("an event kept failing; skipped", append(skipped(env), "error", err)...)
		}

		delete(d.failing, key)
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
