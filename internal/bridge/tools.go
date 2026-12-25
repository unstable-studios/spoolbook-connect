package bridge

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/unstable-studios/spoolbook-connect/pkg/bridgekit"
	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

// ToolEvent is com.github.aux.prusa3d.materials.tool: what is on one tool now.
type ToolEvent struct {
	DeviceID     string `json:"device_id"`
	ToolID       string `json:"tool_id"`
	MaterialUUID string `json:"material_uuid"`
	// SpoolID is nil, or 0, when no spool is on the tool.
	SpoolID *int64 `json:"spool_id"`
}

// Names reads what people call a printer.
type Names interface {
	Name(ctx context.Context, deviceID string) (string, error)
}

const onPrefix = "on/"

// onKey keeps the Materials spool last seen on one tool.
func onKey(deviceID, toolID string) string { return onPrefix + deviceID + "/" + toolID }

// OnTool tells spoolbook a linked spool went on a tool or came off it. Each
// tool's last spool is kept, so the event, which only says what is on the
// tool now, also says what left it. at is when Connect saw the change.
func (b *Bridge) OnTool(ctx context.Context, ev ToolEvent, at time.Time) error {
	b.toolMu.Lock()
	defer b.toolMu.Unlock()

	return b.onTool(ctx, ev, at)
}

// onTool is OnTool, with toolMu held.
func (b *Bridge) onTool(ctx context.Context, ev ToolEvent, at time.Time) error {
	if ev.DeviceID == "" || ev.ToolID == "" {
		return errors.New("materials.tool names no printer or tool")
	}

	var now int64
	if ev.SpoolID != nil && *ev.SpoolID > 0 {
		now = *ev.SpoolID
	}

	key := onKey(ev.DeviceID, ev.ToolID)

	var before int64
	raw, err := b.KV.Get(ctx, key)
	switch {
	case errors.Is(err, bridgekit.ErrNotFound):
	case err != nil:
		return err
	default:
		before, _ = strconv.ParseInt(string(raw), 10, 64)
	}

	if before == now {
		return nil
	}

	if tool := b.toolNumber(ev.ToolID); tool != nil && b.printerFits(ev.DeviceID) {
		if at.IsZero() {
			at = b.Now()
		}

		if err := b.toolChange(ctx, ev.DeviceID, *tool, before, now, at); err != nil {
			return err
		}
	}

	if now == 0 {
		err = b.KV.Delete(ctx, key)
		if errors.Is(err, bridgekit.ErrNotFound) {
			err = nil
		}

		return err
	}

	return b.KV.Put(ctx, key, []byte(strconv.FormatInt(now, 10)))
}

// toolChange queues what left the tool, then what went on it.
func (b *Bridge) toolChange(ctx context.Context, deviceID string, tool int, before, now int64, at time.Time) error {
	stamp := spoolbook.Stamp(at)
	queued := false

	if before != 0 {
		link, err := b.Links.Get(ctx, before)
		switch {
		case errors.Is(err, bridgekit.ErrNotFound):
		case err != nil:
			return err
		default:
			off := &spoolbook.Unloaded{Printer: deviceID, Tool: tool, At: stamp}
			if err := b.Outbox.Tool(ctx, link.Spool, nil, off); err != nil {
				return err
			}

			queued = true
		}
	}

	if now != 0 {
		link, err := b.Links.Get(ctx, now)
		switch {
		case errors.Is(err, bridgekit.ErrNotFound):
		case err != nil:
			return err
		default:
			on := &spoolbook.Loaded{Printer: deviceID, Name: b.printerName(ctx, deviceID), Tool: tool, At: stamp}
			if err := b.Outbox.Tool(ctx, link.Spool, on, nil); err != nil {
				return err
			}

			queued = true
		}
	}

	if queued {
		b.wake()
	}

	return nil
}

// printerName is the printer's name as spoolbook takes it, or "" for none.
func (b *Bridge) printerName(ctx context.Context, deviceID string) string {
	if b.Names == nil {
		return ""
	}

	name, err := b.Names.Name(ctx, deviceID)
	if err != nil {
		if _, seen := b.namesLogged.LoadOrStore(deviceID, true); !seen {
			b.Log.Info("no name for this printer; spoolbook shows its id", "printer", deviceID, "error", err)
		}

		return ""
	}

	return strings.TrimSpace(clip(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}

		return r
	}, name), spoolbook.MaxPrinterLen))
}

// printerFits says spoolbook takes the printer's id (bytes are at least its
// UTF-16 units), logging once per printer it doesn't.
func (b *Bridge) printerFits(deviceID string) bool {
	if len(deviceID) <= spoolbook.MaxPrinterLen {
		return true
	}

	if _, seen := b.namesLogged.LoadOrStore("long\x00"+deviceID, true); !seen {
		b.Log.Info("printer id too long for spoolbook; its tool changes aren't sent", "printer", deviceID)
	}

	return false
}

// onTools is every tool with a spool this module last saw, by printer: tool
// id to Materials spool.
func (b *Bridge) onTools(ctx context.Context) (map[string]map[string]int64, error) {
	keys, err := b.KV.List(ctx, onPrefix)
	if err != nil {
		return nil, err
	}

	out := map[string]map[string]int64{}
	for _, key := range keys {
		rest := strings.TrimPrefix(key, onPrefix)
		// tool ids have no "/"; a printer id might
		i := strings.LastIndex(rest, "/")
		if i <= 0 {
			continue
		}

		raw, err := b.KV.Get(ctx, key)
		if errors.Is(err, bridgekit.ErrNotFound) {
			continue
		}

		if err != nil {
			return nil, err
		}

		id, err := strconv.ParseInt(string(raw), 10, 64)
		if err != nil {
			continue
		}

		if out[rest[:i]] == nil {
			out[rest[:i]] = map[string]int64{}
		}

		out[rest[:i]][rest[i+1:]] = id
	}

	return out, nil
}

// Resync reads the tools again after the event stream lost its place, as
// Materials asks: each printer this module has seen a spool on is compared
// with what Materials answers now, as tool events would have. Run it after
// the window's own events, so its changes, stamped now, are the newest.
func (b *Bridge) Resync(ctx context.Context) error {
	b.toolMu.Lock()
	defer b.toolMu.Unlock()

	seen, err := b.onTools(ctx)
	if err != nil {
		return err
	}

	var errs []error
	for device, tools := range seen {
		now, err := b.Materials.Tools(ctx, device)
		if err != nil {
			errs = append(errs, fmt.Errorf("read the tools of %s: %w", device, err))
			continue
		}

		// none at all: a printer this module may not see (the events reach
		// every printer, the routes only those it may see), not an empty one
		if len(now) == 0 {
			continue
		}

		on := map[string]bool{}
		for _, t := range now {
			on[t.ToolID] = true
			errs = append(errs, b.onTool(ctx, ToolEvent{DeviceID: device, ToolID: t.ToolID, SpoolID: t.SpoolID}, b.Now()))
		}

		// a tool Materials no longer lists on a printer it lists holds nothing
		for tool := range tools {
			if !on[tool] {
				errs = append(errs, b.onTool(ctx, ToolEvent{DeviceID: device, ToolID: tool}, b.Now()))
			}
		}
	}

	return errors.Join(errs...)
}

// Relinked tells spoolbook where a Materials spool is after its link changed:
// the spoolbook spool it was linked to (before, nil for none) comes off the
// tools it is on, and the one it is linked to now goes on them.
func (b *Bridge) Relinked(ctx context.Context, materialsSpool int64, before *bridgekit.Link) error {
	// a tool event between the link change and here would send to one spool
	// and leave the other: one at a time
	b.toolMu.Lock()
	defer b.toolMu.Unlock()

	seen, err := b.onTools(ctx)
	if err != nil {
		return err
	}

	var now *bridgekit.Link
	if link, err := b.Links.Get(ctx, materialsSpool); err == nil {
		now = &link
	} else if !errors.Is(err, bridgekit.ErrNotFound) {
		return err
	}

	if before != nil && now != nil && before.Spool == now.Spool {
		return nil
	}

	stamp := spoolbook.Stamp(b.Now())
	queued := false

	for device, tools := range seen {
		for toolID, id := range tools {
			tool := ToolNumber(toolID)
			if id != materialsSpool || tool == nil || !b.printerFits(device) {
				continue
			}

			if before != nil {
				off := &spoolbook.Unloaded{Printer: device, Tool: *tool, At: stamp}
				if err := b.Outbox.Tool(ctx, before.Spool, nil, off); err != nil {
					return err
				}
			}

			if now != nil {
				on := &spoolbook.Loaded{Printer: device, Name: b.printerName(ctx, device), Tool: *tool, At: stamp}
				if err := b.Outbox.Tool(ctx, now.Spool, on, nil); err != nil {
					return err
				}
			}

			queued = true
		}
	}

	if queued {
		b.wake()
	}

	return nil
}
