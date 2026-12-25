// Package bridge turns Connect Local's events into spoolbook writes: what each
// tool held when a print started, and settling a print's grams once Materials
// stops counting. The store, links and outbox it writes through are in
// pkg/bridgekit. It knows nothing of the SDK: main wires it to Connect through
// small interfaces.
package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/unstable-studios/spoolbook-connect/pkg/bridgekit"
)

// Tool is one printer tool as Materials answers it (GET /printers/tools).
type Tool struct {
	DeviceID string `json:"device_id"`
	// ToolID is the tool, or an MMU slot such as "0.1".
	ToolID string `json:"tool_id"`
	// SpoolID is nil when no spool is on the tool.
	SpoolID   *int64  `json:"spool_id,omitempty"`
	Remaining float64 `json:"remaining_weight_g"`
}

// MaterialsSpool is a spool as Materials answers it (GET /spools).
type MaterialsSpool struct {
	ID           int64   `json:"id"`
	UUID         string  `json:"uuid"`
	MaterialName string  `json:"material_name"`
	BrandName    string  `json:"brand_name"`
	Type         string  `json:"type"`
	ColorRGBA    string  `json:"color_rgba"`
	Remaining    float64 `json:"remaining_weight_g"`
	Archived     *string `json:"archived_at"`
}

// Materials reads the Materials extension.
type Materials interface {
	// Tools returns the tools of one printer.
	Tools(ctx context.Context, deviceID string) ([]Tool, error)
	// Spool returns one spool, and ErrNotFound for none.
	Spool(ctx context.Context, id int64) (MaterialsSpool, error)
}

// SpoolEvent is com.github.aux.prusa3d.materials.spool.
type SpoolEvent struct {
	SpoolID      int64   `json:"spool_id"`
	SpoolUUID    string  `json:"spool_uuid"`
	MaterialUUID string  `json:"material_uuid"`
	Remaining    float64 `json:"remaining_weight_g"`
	Deleted      bool    `json:"deleted,omitempty"`
}

// JobStarted is the part of com.prusa.connect.device.job.started used here.
type JobStarted struct {
	JobID       string    `json:"job_id"`
	Path        string    `json:"path,omitempty"`
	DisplayName string    `json:"display_name,omitempty"`
	Started     time.Time `json:"started"`
}

// JobSettled is the part of com.prusa.connect.device.job.settled used here.
type JobSettled struct {
	JobID       string    `json:"job_id"`
	Path        string    `json:"path,omitempty"`
	DisplayName string    `json:"display_name,omitempty"`
	Started     time.Time `json:"started"`
	Ended       time.Time `json:"ended"`
	Outcome     string    `json:"outcome"`
}

// The outcomes of a print, as event.JobFinished and the rest.
const (
	Finished  = "finished"
	Failed    = "failed"
	Cancelled = "cancelled"
	Unknown   = "unknown"
)

// Job is what each tool held when a print started.
type Job struct {
	DeviceID string    `json:"device_id"`
	JobID    string    `json:"job_id"`
	File     string    `json:"file,omitempty"`
	Tools    []JobTool `json:"tools"`
	// Started is when this module saw the start, which expiry counts from.
	Started time.Time `json:"started"`
	// JobStarted is the event's own start time, part of the print id.
	JobStarted time.Time `json:"job_started"`
}

// JobTool is one tool's spool at the start.
type JobTool struct {
	ToolID    string  `json:"tool_id"`
	SpoolID   int64   `json:"spool_id"`
	Remaining float64 `json:"remaining_weight_g"`
}

const jobPrefix = "job/"

func jobKey(deviceID, jobID string) string { return jobPrefix + deviceID + "/" + jobID }

// RemainingDelay is how long an amount left waits before it goes. A newer one
// restarts the wait, so a spool counting down sends once it settles.
const RemainingDelay = 2 * time.Minute

// JobExpiry is how long a print's start is kept without its settle.
const JobExpiry = 48 * time.Hour

// After a print, the weights are read until two reads SettleEvery apart agree,
// or SettleFor has passed: Materials may still be counting the last grams.
const (
	SettleEvery = 10 * time.Second
	SettleFor   = 2 * time.Minute
)

// Bridge handles the events.
type Bridge struct {
	KV        bridgekit.KV
	Links     *bridgekit.Links
	Outbox    *bridgekit.Outbox
	Materials Materials
	Log       *slog.Logger
	Now       func() time.Time
	// Sleep waits, for the weights to settle. Tests replace it.
	Sleep func(ctx context.Context, d time.Duration) error
	// Devices reads Connect's own record of each printer's print. Optional:
	// without it, an open print is only bounded by its spool and JobExpiry.
	Devices Devices
	// Names reads printers' names for spoolbook to show. Optional.
	Names Names
	// Wake is poked when something is queued. Optional.
	Wake func()
	// NewSpool is poked when Materials reports a spool with no link, which
	// may want a twin. Optional; it must not block.
	NewSpool func()

	toolsLogged sync.Map
	namesLogged sync.Map
	linksLogged sync.Map
	// toolMu holds tool events, resyncs and relinks to one at a time.
	toolMu   sync.Mutex
	cache    readCache
	settler  settler
	settleMu sync.Mutex

	// spoolMu is held from seeing an amount to noting it queued: an event, a
	// settle's last look and Made would else queue an older one last.
	spoolMu sync.Mutex

	seenMu sync.Mutex
	seenAt map[int64]seenWeight
}

// seenWeight is the last amount Materials reported for a spool.
type seenWeight struct {
	remaining float64
	// at is when this module last heard it, and changed the earliest Connect
	// is known to have had it, which may be long before.
	at      time.Time
	changed time.Time
}

// see keeps an amount Materials reported at at.
func (b *Bridge) see(spoolID int64, remaining float64, at time.Time) {
	b.seenMu.Lock()
	defer b.seenMu.Unlock()

	if b.seenAt == nil {
		b.seenAt = map[int64]seenWeight{}
	}

	if was, ok := b.seenAt[spoolID]; ok && was.remaining == remaining && was.changed.Before(at) {
		at = was.changed
	}

	b.seenAt[spoolID] = seenWeight{remaining: remaining, at: b.Now(), changed: at}
}

func (b *Bridge) seen(spoolID int64) (seenWeight, bool) {
	b.seenMu.Lock()
	defer b.seenMu.Unlock()

	w, ok := b.seenAt[spoolID]

	return w, ok
}

// New wires a bridge over one store.
func New(kv bridgekit.KV, materials Materials, log *slog.Logger, now func() time.Time) *Bridge {
	return &Bridge{
		KV: kv, Links: bridgekit.NewLinks(kv, "Materials spool"), Outbox: bridgekit.NewOutbox(kv, log, now),
		Materials: materials, Log: log, Now: now, Sleep: sleep,
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()

	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (b *Bridge) wake() {
	if b.Wake != nil {
		b.Wake()
	}
}

// round keeps a tenth of a gram, as spoolbook does.
func round(g float64) float64 { return math.Round(g*10) / 10 }

// OnSpool queues a linked spool's new amount left. A spool on a tool that is
// printing waits for the print to settle, which sends the amount with it. at
// is when Connect saw the change, zero for now: an event read late, after this
// module was down, still says when.
func (b *Bridge) OnSpool(ctx context.Context, ev SpoolEvent, at time.Time) error {
	if ev.Deleted || ev.SpoolID <= 0 {
		return nil
	}

	if at.IsZero() {
		at = b.Now()
	}

	b.spoolMu.Lock()
	defer b.spoolMu.Unlock()

	remaining := round(max(ev.Remaining, 0))
	b.see(ev.SpoolID, remaining, at)

	return b.queue(ctx, ev.SpoolID, remaining, at)
}

// link is the link of a Materials spool. One that doesn't parse is none, which
// is logged once: nothing of the spool is sent, nor its part of a print.
func (b *Bridge) link(ctx context.Context, spoolID int64) (bridgekit.Link, error) {
	link, err := b.Links.Get(ctx, spoolID)
	if errors.Is(err, bridgekit.ErrUnreadable) {
		if _, seen := b.linksLogged.LoadOrStore(spoolID, true); !seen {
			b.Log.Warn("unreadable link; the spool counts as not linked until it is linked again", "spool", spoolID, "error", err)
		}
	}

	return link, err
}

// queue sends a linked spool's amount, as of at, unless it was the last one
// queued or the spool is printing. Call it with spoolMu held.
func (b *Bridge) queue(ctx context.Context, spoolID int64, remaining float64, at time.Time) error {
	link, err := b.link(ctx, spoolID)
	if errors.Is(err, bridgekit.ErrNotFound) {
		if b.NewSpool != nil {
			b.NewSpool()
		}

		return nil
	}

	if err != nil {
		return err
	}

	if link.Remaining != nil && *link.Remaining == remaining {
		return nil
	}

	if printing, err := b.printing(ctx, spoolID); err != nil || printing {
		return err
	}

	if err := b.Outbox.Remaining(ctx, link.Spool, remaining, at, RemainingDelay); err != nil {
		return err
	}

	b.wake()

	return b.Links.Noted(ctx, link.OutsideSpool, link.Spool, remaining)
}

// Made runs once a Materials spool was linked to the spoolbook spool made for
// it, with an amount as of at, zero for not known. What Materials told of since
// had no link to go to: it goes now.
func (b *Bridge) Made(ctx context.Context, spoolID int64, at time.Time) error {
	b.spoolMu.Lock()
	defer b.spoolMu.Unlock()

	told, ok := b.seen(spoolID)
	if !ok || !told.changed.After(at) {
		return nil
	}

	return b.queue(ctx, spoolID, told.remaining, told.changed)
}

// jobs returns the prints in progress, removing any kept past JobExpiry or
// that doesn't parse. A store that doesn't answer is an error.
func (b *Bridge) jobs(ctx context.Context) ([]Job, error) {
	keys, err := b.KV.List(ctx, jobPrefix)
	if err != nil {
		return nil, err
	}

	jobs := make([]Job, 0, len(keys))
	for _, key := range keys {
		var job Job
		if err := bridgekit.GetJSON(ctx, b.KV, key, &job); err != nil {
			if errors.Is(err, bridgekit.ErrNotFound) {
				continue
			}

			if !errors.Is(err, bridgekit.ErrUnreadable) {
				return nil, fmt.Errorf("read %s: %w", key, err)
			}

			b.Log.Warn("unreadable print record; removed", "key", key, "error", err)
			_ = b.KV.Delete(ctx, key)

			continue
		}

		if b.Now().Sub(job.Started) > JobExpiry {
			b.Log.Info("a print never settled; forgotten", "printer", job.DeviceID, "job", job.JobID)

			if err := b.forget(ctx, job); err != nil {
				return nil, err
			}

			continue
		}

		jobs = append(jobs, job)
	}

	return jobs, nil
}

// Jobs returns the prints in progress, as recorded at their start.
func (b *Bridge) Jobs(ctx context.Context) ([]Job, error) { return b.jobs(ctx) }

// OnJobStarted keeps each tool's spool and its amount left. A printer prints
// one job at a time, so an older one still kept for it never settled: it goes.
func (b *Bridge) OnJobStarted(ctx context.Context, deviceID string, ev JobStarted) error {
	if deviceID == "" || ev.JobID == "" {
		return errors.New("job.started names no printer or job")
	}

	key := jobKey(deviceID, ev.JobID)
	if _, err := b.KV.Get(ctx, key); err == nil {
		// a replay after a restart: the first reading is the one to keep
		return nil
	} else if !errors.Is(err, bridgekit.ErrNotFound) {
		return err
	}

	open, err := b.jobs(ctx)
	if err != nil {
		return err
	}

	if over, err := b.over(ctx, deviceID, ev, open); err != nil || over {
		return err
	}

	b.forgetJobs(deviceID)

	tools, err := b.Materials.Tools(ctx, deviceID)
	if err != nil {
		return fmt.Errorf("read the tools of %s: %w", deviceID, err)
	}

	for _, o := range open {
		if o.DeviceID != deviceID {
			continue
		}

		b.Log.Info("a print never settled; forgotten", "printer", deviceID, "job", o.JobID)

		if err := b.forget(ctx, o); err != nil {
			return err
		}
	}

	job := Job{
		DeviceID: deviceID, JobID: ev.JobID, File: fileName(ev.DisplayName, ev.Path),
		Started: b.Now(), JobStarted: ev.Started,
	}
	for _, t := range tools {
		if t.SpoolID != nil && *t.SpoolID > 0 {
			job.Tools = append(job.Tools, JobTool{ToolID: t.ToolID, SpoolID: *t.SpoolID, Remaining: t.Remaining})
		}
	}

	return bridgekit.PutJSON(ctx, b.KV, key, job)
}

// used is a spool's amount left now and what the print took off it. A spool
// no longer on its tool took nothing that can be told apart.
func (b *Bridge) used(ctx context.Context, start JobTool, now Tool) (remaining, grams float64, err error) {
	if now.SpoolID != nil && *now.SpoolID == start.SpoolID {
		remaining = round(max(now.Remaining, 0))

		return remaining, Grams(start.Remaining, now.Remaining), nil
	}

	spool, err := b.Materials.Spool(ctx, start.SpoolID)
	if errors.Is(err, bridgekit.ErrNotFound) {
		// gone from Materials: keep the amount it started with
		return round(max(start.Remaining, 0)), 0, nil
	}

	if err != nil {
		return 0, 0, fmt.Errorf("read spool %d: %w", start.SpoolID, err)
	}

	return round(max(spool.Remaining, 0)), 0, nil
}

// Grams is what a print took off a spool: the drop in its amount left, never
// below zero. Both are rounded first, so it matches the amounts spoolbook sees.
func Grams(start, now float64) float64 { return round(max(round(start)-round(now), 0)) }

// ToolNumber is spoolbook's tool number, as PrusaSlicer numbers filaments:
// "e" or "e.0" is extruder e, and "0.s" is MMU slot s on the one extruder.
// Anything else (an MMU on a tool past the first) has none: nil.
func ToolNumber(toolID string) *int {
	head, slot, mmu := strings.Cut(toolID, ".")

	e, err := strconv.Atoi(head)
	if err != nil || e < 0 {
		return nil
	}

	n := e
	if mmu {
		s, err := strconv.Atoi(slot)
		switch {
		case err != nil || s < 0:
			return nil
		case s == 0:
			n = e
		case e == 0:
			n = s
		default:
			return nil
		}
	}

	if n > 63 {
		return nil
	}

	return &n
}

// toolNumber is ToolNumber, logging once per tool id it can't number.
func (b *Bridge) toolNumber(toolID string) *int {
	n := ToolNumber(toolID)
	if n == nil {
		if _, seen := b.toolsLogged.LoadOrStore(toolID, true); !seen {
			b.Log.Info("no spoolbook tool number for this tool; prints from it carry none", "tool", toolID)
		}
	}

	return n
}

// fileName is what spoolbook shows for a print: the name the printer shows,
// else the file's own name. At most 200 characters, on one line.
func fileName(display, file string) string {
	name := strings.TrimSpace(display)
	if name == "" && file != "" {
		name = path.Base(file)
	}

	name = strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' {
			return ' '
		}

		return r
	}, name)

	return clip(name, 200)
}

// clip keeps the first n UTF-16 units of s: spoolbook counts them, as
// JavaScript does.
func clip(s string, n int) string {
	units := 0
	for i, r := range s {
		units += max(utf16.RuneLen(r), 1)
		if units > n {
			return s[:i]
		}
	}

	return s
}
