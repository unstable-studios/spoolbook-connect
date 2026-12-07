package bridge

import (
	"context"
	"errors"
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

	if tool := b.toolNumber(ev.ToolID); tool != nil && len(ev.DeviceID) <= spoolbook.MaxPrinterLen {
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
		b.Log.Info("no name for this printer; spoolbook shows its id", "printer", deviceID, "error", err)

		return ""
	}

	return strings.TrimSpace(clip(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}

		return r
	}, name), spoolbook.MaxPrinterLen))
}
