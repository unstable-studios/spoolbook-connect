package bridge

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/unstable-studios/spoolbook-connect/pkg/bridgekit"
	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

// DeviceJob is a print as Connect's own record holds it (device.jobs).
type DeviceJob struct {
	ID          string     `json:"id"`
	Path        string     `json:"path,omitempty"`
	DisplayName string     `json:"display_name,omitempty"`
	Started     time.Time  `json:"started"`
	Ended       *time.Time `json:"ended,omitempty"`
	Outcome     string     `json:"outcome,omitempty"`
}

// Devices reads each printer's current and last print from Connect.
type Devices interface {
	Jobs(ctx context.Context, deviceID string) (current, last *DeviceJob, err error)
}

// Settle is a print that settled, waiting for its weights to settle too.
type Settle struct {
	Job     Job       `json:"job"`
	Outcome string    `json:"outcome"`
	File    string    `json:"file,omitempty"`
	Ended   time.Time `json:"ended"`
	// Queued is when the settle arrived; GiveUpAfter counts from it.
	Queued   time.Time `json:"queued"`
	Attempts int       `json:"attempts,omitempty"`
	// Recorded says the print is queued, or won't be: only the last look at
	// its spools is left (recheck), and it holds back nothing any more.
	Recorded bool `json:"recorded,omitempty"`
	// AsOf dates what the last look finds and Materials never told of. It can
	// look much later, with a spool weighed in between.
	AsOf time.Time `json:"as_of,omitzero"`
	// GaveUp says the print wasn't queued as Materials didn't answer: what it
	// last told of is the newest there is.
	GaveUp bool `json:"gave_up,omitempty"`
}

const settlePrefix = "settle/"

func settleKey(deviceID, jobID string) string { return settlePrefix + deviceID + "/" + jobID }

// GiveUpAfter is how long a settle keeps retrying a Materials that won't
// answer before the print is dropped, and then as long for the last look.
const GiveUpAfter = 24 * time.Hour

// CallTimeout is how long a read of Connect or Materials may take, per page.
// internal/connect ends it then, as the event stream and settles wait for it.
// A write to Materials has no such limit: cut short, it could still be made.
const CallTimeout = 30 * time.Second

// cacheFor is how long a read of a printer's tools or jobs is reused by
// printing(). A failed one is reused for failedFor: every tool of a print
// reports, and each would wait again for an answer that doesn't come. That is
// over a CallTimeout, as the other read may take one in between.
const (
	cacheFor  = 5 * time.Second
	failedFor = CallTimeout + cacheFor
)

type cached[T any] struct {
	at    time.Time
	value T
	err   error
}

type readCache struct {
	mu    sync.Mutex
	tools map[string]cached[[]Tool]
	jobs  map[string]cached[[2]*DeviceJob]
}

// cachedRead answers from held while that is fresh, else reads. A read ended
// by the module stopping says nothing of the printer, and isn't kept.
func cachedRead[T any](ctx context.Context, b *Bridge, held *map[string]cached[T], deviceID string, read func() (T, error)) (T, error) {
	b.cache.mu.Lock()
	c, ok := (*held)[deviceID]
	b.cache.mu.Unlock()

	keep := cacheFor
	if c.err != nil {
		keep = failedFor
	}

	if ok && b.Now().Sub(c.at) < keep {
		return c.value, c.err
	}

	value, err := read()
	if ctx.Err() != nil {
		return value, err
	}

	b.cache.mu.Lock()
	defer b.cache.mu.Unlock()

	if *held == nil {
		*held = map[string]cached[T]{}
	}

	(*held)[deviceID] = cached[T]{at: b.Now(), value: value, err: err}

	return value, err
}

type settler struct {
	mu       sync.Mutex
	inflight map[string]bool
	wake     chan struct{}
}

func (b *Bridge) cachedTools(ctx context.Context, deviceID string) ([]Tool, error) {
	return cachedRead(ctx, b, &b.cache.tools, deviceID, func() ([]Tool, error) {
		return b.Materials.Tools(ctx, deviceID)
	})
}

func (b *Bridge) cachedJobs(ctx context.Context, deviceID string) (current, last *DeviceJob, err error) {
	jobs, err := cachedRead(ctx, b, &b.cache.jobs, deviceID, func() ([2]*DeviceJob, error) {
		current, last, err := b.Devices.Jobs(ctx, deviceID)

		return [2]*DeviceJob{current, last}, err
	})

	return jobs[0], jobs[1], err
}

// printing reports whether a spool belongs to a print still open: one whose
// settle is being worked out, or one that started with it on a tool, that
// Connect still has as the printer's current print, and whose tool still
// holds it. With no answer from Connect the tools decide, and with none from
// Materials it is: the amount is held back, and the print's settle sends it.
// Both answer or fail in time (CallTimeout). The store has no limit
// here, as Connect ends its calls after 10 s, and one cut short on this side
// could still be made: a print's settle would be stored, and seem not to be.
// It is an error when the store doesn't answer: with no print known to hold the
// amount back, none would send it.
func (b *Bridge) printing(ctx context.Context, spoolID int64) (bool, error) {
	settles, err := b.settles(ctx)
	if err != nil {
		return false, err
	}

	for _, s := range settles {
		if !s.Recorded && holds(s.Job, spoolID) {
			return true, nil
		}
	}

	jobs, err := b.jobs(ctx)
	if err != nil {
		return false, err
	}

	for _, job := range jobs {
		if !holds(job, spoolID) {
			continue
		}

		if open, err := b.reconcile(ctx, job); err != nil {
			b.Log.Warn("could not read the printer's print", "printer", job.DeviceID, "error", err)
		} else if !open {
			// settled from Connect's record just now: the settle sends it
			var s Settle

			err := bridgekit.GetJSON(ctx, b.KV, settleKey(job.DeviceID, job.JobID), &s)
			if err == nil && !s.Recorded {
				return true, nil
			}

			if err != nil && !errors.Is(err, bridgekit.ErrNotFound) {
				return false, err
			}

			continue
		}

		tools, err := b.cachedTools(ctx, job.DeviceID)
		if err != nil {
			// the settle sends the amount if it is still printing
			b.Log.Warn("could not read the tools", "printer", job.DeviceID, "error", err)
			return true, nil
		}

		for _, t := range job.Tools {
			if t.SpoolID != spoolID {
				continue
			}

			for _, now := range tools {
				if now.ToolID == t.ToolID && now.SpoolID != nil && *now.SpoolID == spoolID {
					return true, nil
				}
			}
		}
	}

	return false, nil
}

func holds(job Job, spoolID int64) bool {
	for _, t := range job.Tools {
		if t.SpoolID == spoolID {
			return true
		}
	}

	return false
}

// reconcile checks an open print against Connect's record of the printer.
// Still current: open. Connect's last print, ended: its settle was lost, so
// it is settled from that record. Neither: it is forgotten. Without Devices
// it is taken as open.
func (b *Bridge) reconcile(ctx context.Context, job Job) (bool, error) {
	if b.Devices == nil {
		return true, nil
	}

	current, last, err := b.cachedJobs(ctx, job.DeviceID)
	if err != nil {
		return true, err
	}

	if sameJob(current, job) {
		return true, nil
	}

	if sameJob(last, job) && last.Ended != nil {
		b.Log.Info("a print ended without its settle event; settled from Connect's record",
			"printer", job.DeviceID, "job", job.JobID, "outcome", last.Outcome)

		return false, b.OnJobSettled(ctx, job.DeviceID, JobSettled{
			JobID: job.JobID, Path: last.Path, DisplayName: last.DisplayName,
			Started: last.Started, Ended: *last.Ended, Outcome: last.Outcome,
		})
	}

	if b.mayStillSettle(job, current, last) {
		return true, nil
	}

	b.Log.Info("Connect no longer has this print; forgotten", "printer", job.DeviceID, "job", job.JobID)

	return false, b.forget(ctx, job)
}

// SettleLag is how late a print's settle event can still come. The stream waits
// while an event is tried again (internal/connect, RetryFor): up to 14 minutes
// for 8 printers' starts in one outage.
const SettleLag = 30 * time.Minute

// mayStillSettle says whether a print Connect has only later ones for may have
// its settle event waiting in the stream, which lags what Connect answers:
// until the first of those started SettleLag ago.
func (b *Bridge) mayStillSettle(job Job, prints ...*DeviceJob) bool {
	started := job.JobStarted
	if started.IsZero() {
		started = job.Started
	}

	later := false
	for _, p := range prints {
		if p == nil || !p.Started.After(started) {
			continue
		}

		if b.Now().Sub(p.Started) >= SettleLag {
			return false
		}

		later = true
	}

	return later
}

// forget drops a print that won't settle. What its spools reported was held
// back for that, so they get a settle's last look.
func (b *Bridge) forget(ctx context.Context, job Job) error {
	b.settleMu.Lock()
	defer b.settleMu.Unlock()

	if err := b.noteEnded(ctx, job); err != nil {
		return err
	}

	key := settleKey(job.DeviceID, job.JobID)

	_, err := b.KV.Get(ctx, key)
	if errors.Is(err, bridgekit.ErrNotFound) {
		// before the print goes: cut short between the two, it is forgotten again
		err = bridgekit.PutJSON(ctx, b.KV, key, Settle{Job: job, Queued: b.Now(), Recorded: true, AsOf: b.Now()})
	}

	if err != nil {
		return err
	}

	if err := b.KV.Delete(ctx, jobKey(job.DeviceID, job.JobID)); err != nil && !errors.Is(err, bridgekit.ErrNotFound) {
		return err
	}

	b.wakeSettler()

	return nil
}

// startWindow is how far Connect's start of a print may be from when this
// module saw it start, for a print whose start event carried no time.
const startWindow = 15 * time.Minute

// sameJob reports whether Connect's print is this one: the same id and the
// same start, so a job id used again isn't taken for an older print.
func sameJob(dj *DeviceJob, job Job) bool {
	if dj == nil || dj.ID != job.JobID {
		return false
	}

	if !job.JobStarted.IsZero() {
		return dj.Started.Equal(job.JobStarted)
	}

	d := dj.Started.Sub(job.Started)

	return d > -startWindow && d < startWindow
}

// forgetJobs drops a printer's cached device.jobs answer.
func (b *Bridge) forgetJobs(deviceID string) {
	b.cache.mu.Lock()
	delete(b.cache.jobs, deviceID)
	b.cache.mu.Unlock()
}

// Reconcile checks every open print against Connect, so a lost settle is
// found even if its spool never reports again.
func (b *Bridge) Reconcile(ctx context.Context) {
	jobs, err := b.jobs(ctx)
	if err != nil {
		b.Log.Warn("could not read the prints in progress", "error", err)
		return
	}

	for _, job := range jobs {
		if _, err := b.reconcile(ctx, job); err != nil {
			b.Log.Warn("could not read the printer's print", "printer", job.DeviceID, "error", err)
		}
	}
}

func (b *Bridge) settles(ctx context.Context) ([]Settle, error) {
	keys, err := b.KV.List(ctx, settlePrefix)
	if err != nil {
		return nil, err
	}

	out := make([]Settle, 0, len(keys))
	for _, key := range keys {
		var s Settle
		if err := bridgekit.GetJSON(ctx, b.KV, key, &s); err != nil {
			if errors.Is(err, bridgekit.ErrNotFound) {
				continue
			}

			if !errors.Is(err, bridgekit.ErrUnreadable) {
				return nil, fmt.Errorf("read %s: %w", key, err)
			}

			b.Log.Warn("unreadable settle record; removed", "key", key, "error", err)
			_ = b.KV.Delete(ctx, key)

			continue
		}

		out = append(out, s)
	}

	return out, nil
}

// OnJobSettled keeps the print for the settle worker and returns: working out
// its grams waits for the weights, which mustn't hold up the event stream.
func (b *Bridge) OnJobSettled(ctx context.Context, deviceID string, ev JobSettled) error {
	// the event and a reconcile may both settle one print: one at a time,
	// and the second finds the job gone
	b.settleMu.Lock()
	defer b.settleMu.Unlock()

	key := jobKey(deviceID, ev.JobID)

	if _, err := b.KV.Get(ctx, settleKey(deviceID, ev.JobID)); err == nil {
		return nil
	} else if !errors.Is(err, bridgekit.ErrNotFound) {
		return err
	}

	var job Job
	if err := bridgekit.GetJSON(ctx, b.KV, key, &job); err != nil {
		if errors.Is(err, bridgekit.ErrNotFound) {
			ended, err := b.ended(ctx, deviceID)
			if err != nil || slices.ContainsFunc(ended, func(e endedJob) bool { return e.JobID == ev.JobID }) {
				if err == nil {
					b.Log.Info("a print that settled or was forgotten before settled again; ignored", "printer", deviceID, "job", ev.JobID)
				}

				return err
			}

			b.Log.Info("a print settled that started before this module watched; not recorded",
				"printer", deviceID, "job", ev.JobID)

			return nil
		}

		return err
	}

	if err := b.noteEnded(ctx, job); err != nil {
		return err
	}

	if job.JobStarted.IsZero() {
		job.JobStarted = ev.Started
	}

	file := fileName(ev.DisplayName, ev.Path)
	if file == "" {
		file = job.File
	}

	ended := ev.Ended
	if ended.IsZero() {
		ended = b.Now()
	}

	s := Settle{Job: job, Outcome: ev.Outcome, File: file, Ended: ended, Queued: b.Now()}
	// not a print that ended before it started: the clock was set back meanwhile
	if job.Started.After(ended) && !job.JobStarted.After(ended) {
		b.Log.Warn("a print's start was handled after its end, so its grams aren't known; not recorded",
			"printer", deviceID, "job", ev.JobID, "file", file, "late", job.Started.Sub(ended).String())

		s.Recorded, s.AsOf = true, ended
	}

	if err := bridgekit.PutJSON(ctx, b.KV, settleKey(deviceID, ev.JobID), s); err != nil {
		return err
	}

	if err := b.KV.Delete(ctx, key); err != nil && !errors.Is(err, bridgekit.ErrNotFound) {
		return err
	}

	b.wakeSettler()

	return nil
}

func (b *Bridge) wakeSettler() {
	b.settler.mu.Lock()
	w := b.settler.wake
	b.settler.mu.Unlock()

	if w != nil {
		select {
		case w <- struct{}{}:
		default:
		}
	}
}

// RunSettles works out each settled print until ctx ends: those kept from
// before a restart, and each new one. Every few minutes it also reconciles
// the open prints with Connect.
func (b *Bridge) RunSettles(ctx context.Context) {
	wake := make(chan struct{}, 1)

	b.settler.mu.Lock()
	b.settler.wake = wake
	b.settler.inflight = map[string]bool{}
	b.settler.mu.Unlock()

	var wg sync.WaitGroup
	defer wg.Wait()

	tick := time.NewTicker(5 * time.Minute)
	defer tick.Stop()

	for {
		settles, err := b.settles(ctx)
		if err != nil && ctx.Err() == nil {
			b.Log.Warn("could not read the prints settling", "error", err)
		}

		for _, s := range settles {
			key := settleKey(s.Job.DeviceID, s.Job.JobID)

			b.settler.mu.Lock()
			busy := b.settler.inflight[key]
			b.settler.inflight[key] = true
			b.settler.mu.Unlock()

			if busy {
				continue
			}

			wg.Go(func() {
				b.Settle(ctx, s)

				b.settler.mu.Lock()
				delete(b.settler.inflight, key)
				b.settler.mu.Unlock()
			})
		}

		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-tick.C:
			b.Reconcile(ctx)
		}
	}
}

// errSettled ends a settle another run finished.
var errSettled = errors.New("bridge: another run finished this settle")

// Settle works out one settled print and queues its updates, then looks at its
// spools once more (recheck), each retried until it works or GiveUpAfter has
// passed. The record stays until both are done, so a restart picks up where
// it was.
func (b *Bridge) Settle(ctx context.Context, s Settle) {
	key := settleKey(s.Job.DeviceID, s.Job.JobID)

	// a listing from before another run finished it: nothing to do
	if kept, err := b.settleKept(ctx, key); err != nil || !kept {
		return
	}

	if !s.Recorded {
		err := b.retry(ctx, key, &s, "settle a print", func() error { return b.settle(ctx, s) })
		if errors.Is(err, errSettled) || ctx.Err() != nil {
			return
		}

		s.Recorded, s.AsOf, s.Queued, s.Attempts = true, b.Now(), b.Now(), 0

		if err != nil {
			b.Log.Error("could not read Materials for a day; print not recorded",
				"printer", s.Job.DeviceID, "job", s.Job.JobID, "error", err)

			// no telling what the day changed: as the print left them
			s.AsOf, s.GaveUp = s.Ended, true
		}

		// not after the last look, which can take a day
		b.wake()
	}

	stored := false
	err := b.retry(ctx, key, &s, "look at a print's spools again", func() error {
		// first: while the print isn't recorded, it holds its spools back
		if !stored {
			if err := b.recorded(ctx, key, s); err != nil {
				return err
			}

			stored = true
		}

		return b.recheck(ctx, s)
	})
	if errors.Is(err, errSettled) || ctx.Err() != nil {
		return
	}

	if err != nil {
		b.Log.Error("could not look at a print's spools again for a day; an amount held back goes with their next change",
			"printer", s.Job.DeviceID, "job", s.Job.JobID, "error", err)
	}

	b.settleMu.Lock()
	if err := b.KV.Delete(ctx, key); err != nil && !errors.Is(err, bridgekit.ErrNotFound) {
		b.Log.Warn("could not remove a settled print", "key", key, "error", err)
	}
	b.settleMu.Unlock()
}

// retry runs do until it works, with backoff, keeping the tries in the record.
// It answers do's error once GiveUpAfter has passed since s.Queued, errSettled
// when the record is gone, and ctx's error when that ends.
func (b *Bridge) retry(ctx context.Context, key string, s *Settle, what string, do func() error) error {
	for {
		err := do()
		if err == nil {
			return nil
		}

		if ctx.Err() != nil {
			return ctx.Err()
		}

		s.Attempts++
		if b.Now().Sub(s.Queued) >= GiveUpAfter {
			return err
		}

		wait := min(bridgekit.Backoff(s.Attempts)/3, 5*time.Minute)
		if s.Attempts == 1 || s.Attempts%10 == 0 {
			b.Log.Warn("could not "+what+"; will retry",
				"printer", s.Job.DeviceID, "job", s.Job.JobID, "attempt", s.Attempts, "error", err)
		}

		b.settleMu.Lock()
		kept, err := b.settleKept(ctx, key)
		if kept {
			_ = bridgekit.PutJSON(ctx, b.KV, key, *s)
		}
		b.settleMu.Unlock()

		if err == nil && !kept {
			return errSettled
		}

		if err := b.Sleep(ctx, wait); err != nil {
			return err
		}
	}
}

// settleKept says whether a settle's record is still there.
func (b *Bridge) settleKept(ctx context.Context, key string) (bool, error) {
	_, err := b.KV.Get(ctx, key)
	if errors.Is(err, bridgekit.ErrNotFound) {
		return false, nil
	}

	return err == nil, err
}

// recorded keeps that a settle's print is recorded. The print's own record is
// gone by then, unless the store failed between storing the settle and removing
// it: left there, it would settle again.
func (b *Bridge) recorded(ctx context.Context, key string, s Settle) error {
	b.settleMu.Lock()
	defer b.settleMu.Unlock()

	if err := bridgekit.PutJSON(ctx, b.KV, key, s); err != nil {
		return err
	}

	var job Job

	started := jobKey(s.Job.DeviceID, s.Job.JobID)
	switch err := bridgekit.GetJSON(ctx, b.KV, started, &job); {
	case errors.Is(err, bridgekit.ErrNotFound), errors.Is(err, bridgekit.ErrUnreadable):
		return nil
	case err != nil:
		return err
	case !job.Started.Equal(s.Job.Started):
		// a later print with the same id
		return nil
	}

	if err := b.KV.Delete(ctx, started); err != nil && !errors.Is(err, bridgekit.ErrNotFound) {
		return err
	}

	return nil
}

// recheck reads each linked spool of a settled print once more: an amount
// left reported while it settled was held back, and goes now if it moved, as
// of when it was reported, else s.AsOf. If the settle gave up, nothing was
// queued, so with Materials still down the last amount it told of goes. An
// error is for a spool that has to be looked at again; the others are done,
// and another look finds nothing new.
func (b *Bridge) recheck(ctx context.Context, s Settle) error {
	var errs []error

	for _, t := range s.Job.Tools {
		_, err := b.Links.Get(ctx, t.SpoolID)
		if errors.Is(err, bridgekit.ErrNotFound) {
			continue
		}

		if err == nil {
			err = b.recheckSpool(ctx, t.SpoolID, s)
		}

		if err != nil {
			errs = append(errs, fmt.Errorf("spool %d: %w", t.SpoolID, err))
		}
	}

	return errors.Join(errs...)
}

func (b *Bridge) recheckSpool(ctx context.Context, spoolID int64, s Settle) error {
	before, ok := b.seen(spoolID)

	spool, err := b.Materials.Spool(ctx, spoolID)
	if errors.Is(err, bridgekit.ErrNotFound) {
		return nil
	}

	remaining := round(max(spool.Remaining, 0))
	if err != nil {
		if !s.GaveUp || !ok {
			return err
		}

		b.Log.Warn("could not read a spool after its print", "spool", spoolID, "error", err)

		remaining = before.remaining
	}

	b.spoolMu.Lock()
	defer b.spoolMu.Unlock()

	// an event since then may be newer than this read, and went itself
	told, ok := b.seen(spoolID)
	if told != before {
		return nil
	}

	// another amount than the last one told of is newer than that
	at := s.AsOf
	if ok && (told.remaining == remaining || told.changed.After(at)) {
		at = told.changed
	}

	return b.queue(ctx, spoolID, remaining, at)
}

// linkedTools are the print's tools whose spools are linked.
func (b *Bridge) linkedTools(ctx context.Context, job Job) ([]JobTool, map[int64]bridgekit.Link, error) {
	var tools []JobTool
	links := map[int64]bridgekit.Link{}

	for _, t := range job.Tools {
		link, err := b.Links.Get(ctx, t.SpoolID)
		if errors.Is(err, bridgekit.ErrNotFound) {
			continue
		}

		if err != nil {
			return nil, nil, err
		}

		tools = append(tools, t)
		links[t.SpoolID] = link
	}

	return tools, links, nil
}

func (b *Bridge) settle(ctx context.Context, s Settle) error {
	starts, links, err := b.linkedTools(ctx, s.Job)
	if err != nil {
		return err
	}

	if len(starts) == 0 {
		return nil
	}

	tools, err := b.settledTools(ctx, s.Job.DeviceID, starts, s.Queued)
	if err != nil {
		return err
	}

	now := map[string]Tool{}
	for _, t := range tools {
		now[t.ToolID] = t
	}

	type queued struct {
		link      bridgekit.Link
		remaining float64
		grams     float64
		tool      string
	}

	// read everything first: a Materials error retries the whole settle
	var out []queued
	for _, start := range starts {
		remaining, grams, err := b.used(ctx, start, now[start.ToolID])
		if err != nil {
			return err
		}

		out = append(out, queued{links[start.SpoolID], remaining, grams, start.ToolID})
	}

	record := s.Outcome == Finished || s.Outcome == Failed

	for _, q := range out {
		// as the print left it, not as of this read: that can be a day later,
		// with the spool weighed in between. Unless Materials told of this
		// amount since the print.
		at := s.Ended
		if seen, ok := b.seen(q.link.OutsideSpool); ok && seen.remaining == q.remaining && seen.changed.After(at) {
			at = seen.changed
		}

		if record {
			p := spoolbook.Print{
				Print: bridgekit.PrintID(s.Job.DeviceID, s.Job.JobID, s.Job.JobStarted, q.tool),
				Tool:  b.toolNumber(q.tool),
				Date:  s.Ended.Local().Format(time.DateOnly),
				Grams: q.grams,
				File:  s.File,
			}
			if err := b.Outbox.Print(ctx, q.link.Spool, q.remaining, at, p, s.Ended); err != nil {
				return err
			}
		} else if q.link.Remaining == nil || *q.link.Remaining != q.remaining {
			if err := b.Outbox.Remaining(ctx, q.link.Spool, q.remaining, at, 0); err != nil {
				return err
			}
		}

		if err := b.Links.Noted(ctx, q.link.OutsideSpool, q.link.Spool, q.remaining); err != nil {
			return err
		}
	}

	return nil
}

// settledTools reads a printer's tools until the weights have settled: each
// read matches what Materials' own spool events said after the settle, or
// they changed since the first read and two reads SettleEvery apart agree.
// Or else SettleFor has passed.
func (b *Bridge) settledTools(ctx context.Context, deviceID string, starts []JobTool, since time.Time) ([]Tool, error) {
	told := func(tools []Tool) bool {
		for _, start := range starts {
			found := false
			for _, t := range tools {
				if t.ToolID != start.ToolID {
					continue
				}

				found = true
				seen, ok := b.seen(start.SpoolID)
				if t.SpoolID == nil || *t.SpoolID != start.SpoolID || !ok ||
					seen.at.Before(since) || seen.remaining != round(max(t.Remaining, 0)) {
					return false
				}
			}

			if !found {
				return false
			}
		}

		return true
	}

	read := func() ([]Tool, string, error) {
		tools, err := b.Materials.Tools(ctx, deviceID)
		if err != nil {
			return nil, "", fmt.Errorf("read the tools of %s: %w", deviceID, err)
		}

		var sig strings.Builder
		for _, start := range starts {
			for _, t := range tools {
				if t.ToolID == start.ToolID {
					id := int64(0)
					if t.SpoolID != nil {
						id = *t.SpoolID
					}

					fmt.Fprintf(&sig, "%s=%d:%.1f;", t.ToolID, id, round(t.Remaining))
				}
			}
		}

		return tools, sig.String(), nil
	}

	tools, first, err := read()
	if err != nil {
		return nil, err
	}

	if told(tools) {
		return tools, nil
	}

	last := first
	for waited := time.Duration(0); waited < SettleFor; waited += SettleEvery {
		if err := b.Sleep(ctx, SettleEvery); err != nil {
			return nil, err
		}

		var now string
		if tools, now, err = read(); err != nil {
			return nil, err
		}

		if (now != first && now == last) || told(tools) {
			return tools, nil
		}

		last = now
	}

	return tools, nil
}
