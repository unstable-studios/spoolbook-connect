package bridgekit

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

// Sender makes one spoolbook write (spoolbook.Client).
type Sender interface {
	Send(ctx context.Context, spool spoolbook.Spool, update spoolbook.Update) (spoolbook.Result, error)
}

// Entry is one queued write.
type Entry struct {
	// Key is where it is kept: one per spool for an amount left and one for
	// the tool it went on (a newer one replaces it), one per spool, printer
	// and tool for coming off it, one per print id for a print.
	Key   string           `json:"key"`
	Spool spoolbook.Spool  `json:"spool"`
	Body  spoolbook.Update `json:"body"`
	// Seq orders entries: older first.
	Seq       int64     `json:"seq"`
	Attempts  int       `json:"attempts"`
	NotBefore time.Time `json:"not_before"`
	LastError string    `json:"last_error,omitempty"`
	// MissingSince is when spoolbook first answered 404 for it.
	MissingSince *time.Time `json:"missing_since,omitempty"`
}

// Pause holds the whole queue while spoolbook refuses the setup itself (a
// revoked token, a role or limit, a moved address).
type Pause struct {
	Until    time.Time `json:"until"`
	Status   int       `json:"status"`
	Error    string    `json:"error"`
	Attempts int       `json:"attempts"`
	// Settings is a hash of the settings it was paused under: new settings
	// lift it.
	Settings string `json:"settings,omitempty"`
}

const (
	outboxPrefix = "outbox/"
	badPrefix    = "bad/"
	// untimedPrefix isn't under outboxPrefix: its records aren't entries
	untimedPrefix = "untimed/"
	seqKey        = "outbox-seq"
	pauseKey      = "outbox-pause"
)

// A paused queue tries again after PauseBase, doubled each time, at most
// PauseMax.
const (
	PauseBase = 15 * time.Minute
	PauseMax  = 6 * time.Hour
)

// A spool spoolbook doesn't know is tried at least every MissingRetry, and
// dropped after MissingFor.
const (
	MissingRetry = time.Hour
	MissingMax   = 6 * time.Hour
	MissingFor   = 7 * 24 * time.Hour
)

func pauseFor(attempt int) time.Duration {
	d := PauseBase
	for i := 1; i < attempt && d < PauseMax; i++ {
		d *= 2
	}

	return min(d, PauseMax)
}

// Backoff for a retry: Base doubled per attempt, at most Max.
const (
	BackoffBase = 30 * time.Second
	BackoffMax  = time.Hour
)

// Backoff is the wait before the given attempt (1 is the first retry).
func Backoff(attempt int) time.Duration {
	d := BackoffBase
	for i := 1; i < attempt && d < BackoffMax; i++ {
		d *= 2
	}

	return min(d, BackoffMax)
}

// Outbox keeps writes until spoolbook takes them.
type Outbox struct {
	kv  KV
	log *slog.Logger
	now func() time.Time

	mu  sync.Mutex
	seq int64
	// rateUntil holds every send after a 429: the limit is per token.
	rateUntil time.Time
	// removals are the entries that are done with and couldn't be removed, by
	// key: Flush removes them later instead of sending them again. It forgets
	// one that is gone from the queue or replaced.
	removals map[string]removal
	// settings is the hash of the settings in force.
	settings string
	// migrated is set once Migrate has converted every record, after which a
	// queued update with no spool is one no conversion can fix.
	migrated atomic.Bool
}

// removal is one entry to remove: which, and when to try again.
type removal struct {
	seq   int64
	tries int
	next  time.Time
}

// SettingsHash is what a pause remembers of the settings: a hash, so the
// token isn't kept in the clear a second time.
func SettingsHash(url, library, token string) string {
	sum := sha256.Sum256([]byte(url + "\x00" + library + "\x00" + token))

	return hex.EncodeToString(sum[:])
}

// UseSettings says which settings are in force. A pause made under other
// settings is lifted; one made under these is kept, with its attempts and
// its wait.
func (o *Outbox) UseSettings(ctx context.Context, hash string) error {
	o.mu.Lock()
	o.settings = hash
	o.mu.Unlock()

	p, err := o.Paused(ctx)
	if err != nil || p == nil || p.Settings == hash {
		return err
	}

	o.log.Info("the settings changed; trying spoolbook again")

	return o.Resume(ctx)
}

// NewOutbox returns the outbox in kv.
func NewOutbox(kv KV, log *slog.Logger, now func() time.Time) *Outbox {
	return &Outbox{kv: kv, log: log, now: now, removals: map[string]removal{}}
}

// remainingKey is per spool. Spool ids can be long, and a key is at most 150
// bytes, so it is a hash.
func remainingKey(spool spoolbook.Spool) string {
	sum := sha256.Sum256([]byte(spool.String()))

	return outboxPrefix + "r/" + hex.EncodeToString(sum[:16])
}

func printKey(id string) string { return outboxPrefix + "p/" + id }

// finishedKey is per spool: the latest says whether it is used up.
func finishedKey(spool spoolbook.Spool) string {
	sum := sha256.Sum256([]byte(spool.String()))

	return outboxPrefix + "f/" + hex.EncodeToString(sum[:16])
}

// loadKey is per spool: where a spool went last wins over where it went
// before.
func loadKey(spool spoolbook.Spool) string {
	sum := sha256.Sum256([]byte(spool.String()))

	return outboxPrefix + "t/" + hex.EncodeToString(sum[:16])
}

// unloadKey is per spool, printer and tool: coming off one tool says nothing
// about another, so each is kept until it goes.
func unloadKey(spool spoolbook.Spool, u *spoolbook.Unloaded) string {
	sum := sha256.Sum256([]byte(spool.String() + "\x00" + u.Printer + "\x00" + strconv.Itoa(u.Tool)))

	return outboxPrefix + "u/" + hex.EncodeToString(sum[:16])
}

// nextSeq hands out increasing numbers, kept in the store so they keep rising
// across a restart. Call it with mu held.
func (o *Outbox) nextSeq(ctx context.Context) (int64, error) {
	if o.seq == 0 {
		raw, err := o.kv.Get(ctx, seqKey)
		switch {
		case errors.Is(err, ErrNotFound):
		case err != nil:
			return 0, err
		default:
			o.seq, _ = strconv.ParseInt(string(raw), 10, 64)
		}
	}

	o.seq++

	return o.seq, o.kv.Put(ctx, seqKey, []byte(strconv.FormatInt(o.seq, 10)))
}

// queued is what waits under key, empty for nothing or for a record that can't
// be read, which a new one replaces.
func (o *Outbox) queued(ctx context.Context, key string) (Entry, error) {
	var e Entry

	err := GetJSON(ctx, o.kv, key, &e)
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrUnreadable) {
		return Entry{}, nil
	}

	return e, err
}

// stamp is at as an update carries it. Nothing queued happened later than
// now, and spoolbook refuses a time ahead of its clock: none, or a later one,
// is now.
func (o *Outbox) stamp(at time.Time) string {
	if now := o.now(); at.IsZero() || at.After(now) {
		at = now
	}

	return spoolbook.Stamp(at)
}

// Remaining queues a spool's amount left, as it was at at, to go after delay.
// A newer one for the same spool replaces an older one that hasn't gone yet,
// its time too. at is sent as it is however late the update goes.
func (o *Outbox) Remaining(ctx context.Context, spool spoolbook.Spool, grams float64, at time.Time, delay time.Duration) error {
	o.mu.Lock()
	defer o.mu.Unlock()

	older, err := o.queued(ctx, remainingKey(spool))
	if err != nil {
		return err
	}

	seq, err := o.nextSeq(ctx)
	if err != nil {
		return err
	}

	g := grams
	e := Entry{
		Key: remainingKey(spool), Spool: spool, Body: spoolbook.Update{Remaining: &g, At: o.stamp(at)},
		Seq: seq, NotBefore: o.now().Add(delay),
	}

	// a 404's clock runs on for the spool, not for one update
	if older.MissingSince != nil {
		e.MissingSince = older.MissingSince
		e.NotBefore = later(e.NotBefore, older.NotBefore)
	}

	return PutJSON(ctx, o.kv, e.Key, e)
}

// Finished queues marking a spool used up (or back in stock). A newer one
// for the same spool replaces one that hasn't gone yet.
func (o *Outbox) Finished(ctx context.Context, spool spoolbook.Spool, finished bool) error {
	o.mu.Lock()
	defer o.mu.Unlock()

	seq, err := o.nextSeq(ctx)
	if err != nil {
		return err
	}

	f := finished
	e := Entry{Key: finishedKey(spool), Spool: spool, Body: spoolbook.Update{Finished: &f}, Seq: seq, NotBefore: o.now()}

	return PutJSON(ctx, o.kv, e.Key, e)
}

// Tool queues a spool going on a printer's tool (loaded) or off it
// (unloaded), whichever isn't nil. A spool keeps one queued load, the latest,
// and one queued unload per printer and tool; they go in the order they were
// queued, and spoolbook's own checks (a later load wins, an unload clears only
// its own tool) settle the rest. One older than what is queued under its key
// (a replayed event) is dropped.
func (o *Outbox) Tool(ctx context.Context, spool spoolbook.Spool, loaded *spoolbook.Loaded, unloaded *spoolbook.Unloaded) error {
	if (loaded == nil) == (unloaded == nil) {
		return errors.New("outbox: a tool change is loaded or unloaded")
	}

	o.mu.Lock()
	defer o.mu.Unlock()

	e := Entry{Spool: spool, Body: spoolbook.Update{Loaded: loaded, Unloaded: unloaded}, NotBefore: o.now()}
	at := ""
	if loaded != nil {
		e.Key, at = loadKey(spool), loaded.At
	} else {
		e.Key, at = unloadKey(spool, unloaded), unloaded.At
	}

	older, err := o.queued(ctx, e.Key)
	if err != nil {
		return err
	}

	if stampAfter(older.Body, at) {
		return nil
	}

	if older.MissingSince != nil {
		e.MissingSince = older.MissingSince
		e.NotBefore = later(e.NotBefore, older.NotBefore)
	}

	seq, err := o.nextSeq(ctx)
	if err != nil {
		return err
	}

	e.Seq = seq

	return PutJSON(ctx, o.kv, e.Key, e)
}

// stampAfter says the tool change queued in body is from after at.
func stampAfter(body spoolbook.Update, at string) bool {
	var queued string
	switch {
	case body.Loaded != nil:
		queued = body.Loaded.At
	case body.Unloaded != nil:
		queued = body.Unloaded.At
	default:
		return false
	}

	q, err1 := time.Parse(time.RFC3339Nano, queued)
	t, err2 := time.Parse(time.RFC3339Nano, at)

	return err1 == nil && err2 == nil && q.After(t)
}

// Print queues a print that finished at ended, with the amount left after it,
// as it was at at. It supersedes a queued amount left for the spool, which is
// older. Both times are sent as they are however late the update goes.
func (o *Outbox) Print(ctx context.Context, spool spoolbook.Spool, remaining float64, at time.Time, print spoolbook.Print, ended time.Time) error {
	o.mu.Lock()
	defer o.mu.Unlock()

	older, err := o.queued(ctx, remainingKey(spool))
	if err != nil {
		return err
	}

	seq, err := o.nextSeq(ctx)
	if err != nil {
		return err
	}

	r, p := remaining, print
	p.At = o.stamp(ended)
	e := Entry{
		Key: printKey(print.Print), Spool: spool, Body: spoolbook.Update{Remaining: &r, Print: &p, At: o.stamp(at)},
		Seq: seq, NotBefore: o.now(),
	}

	if older.MissingSince != nil {
		e.MissingSince = older.MissingSince
		e.NotBefore = older.NotBefore
	}

	if err := o.kv.Delete(ctx, remainingKey(spool)); err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}

	return PutJSON(ctx, o.kv, e.Key, e)
}

// Pending returns every queued entry, oldest first.
func (o *Outbox) Pending(ctx context.Context) ([]Entry, error) {
	o.mu.Lock()
	defer o.mu.Unlock()

	return o.pending(ctx, false)
}

// pendingToSend is Pending for the sender, which also moves aside what can't
// be sent. A read (the status) never writes.
func (o *Outbox) pendingToSend(ctx context.Context) ([]Entry, error) {
	o.mu.Lock()
	defer o.mu.Unlock()

	return o.pending(ctx, true)
}

func (o *Outbox) pending(ctx context.Context, repair bool) ([]Entry, error) {
	keys, err := o.kv.List(ctx, outboxPrefix)
	if err != nil {
		return nil, err
	}

	entries := make([]Entry, 0, len(keys))
	for _, key := range keys {
		raw, err := o.kv.Get(ctx, key)
		if errors.Is(err, ErrNotFound) {
			continue
		}

		if err != nil {
			return nil, fmt.Errorf("read %s: %w", key, err)
		}

		var e Entry
		if err := json.Unmarshal(raw, &e); err != nil || e.Key != key {
			// a read (the status) never writes: the sender moves it
			if repair {
				o.quarantine(ctx, key, raw, err)
			}

			continue
		}

		// no spool to send to. Before Migrate has run it may be an update in
		// an older format, which it converts: left alone. After, it is one an
		// older release rewrote (a rollback), moved aside like an unreadable
		// one, by the sender only.
		if err := e.Spool.Validate(); err != nil {
			if repair && o.migrated.Load() {
				o.quarantine(ctx, key, raw, err)
			}

			continue
		}

		entries = append(entries, e)
	}

	sortEntries(entries)

	return entries, nil
}

// quarantine moves a record that can't be read out of the queue, to bad/, so
// it can't hold up the rest.
func (o *Outbox) quarantine(ctx context.Context, key string, raw []byte, cause error) {
	o.log.Error("unreadable queued update; moved aside", "key", key, "to", badPrefix+key, "error", cause)

	if err := o.kv.Put(ctx, badPrefix+key, raw); err != nil {
		o.log.Warn("could not keep the unreadable update", "key", key, "error", err)
	}

	if err := o.kv.Delete(ctx, key); err != nil && !errors.Is(err, ErrNotFound) {
		o.log.Warn("could not remove the unreadable update", "key", key, "error", err)
	}
}

// Paused returns the pause in force, nil for none.
func (o *Outbox) Paused(ctx context.Context) (*Pause, error) {
	var p Pause
	err := GetJSON(ctx, o.kv, pauseKey, &p)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}

	if err != nil {
		return nil, err
	}

	return &p, nil
}

// Active is the pause while it holds the queue: its wait not over, or
// updates still waiting for the send that will tell. Nil otherwise.
func (o *Outbox) Active(ctx context.Context) (*Pause, error) {
	p, err := o.Paused(ctx)
	if err != nil || p == nil {
		return nil, err
	}

	if p.Until.After(o.now()) {
		return p, nil
	}

	pending, err := o.Pending(ctx)
	if err != nil || len(pending) == 0 {
		return nil, err
	}

	return p, nil
}

// Resume lifts a pause, as new settings or a successful send do.
func (o *Outbox) Resume(ctx context.Context) error {
	if err := o.kv.Delete(ctx, pauseKey); err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}

	return nil
}

func (o *Outbox) pause(ctx context.Context, held *Pause, failure *spoolbook.Error) time.Time {
	o.mu.Lock()
	p := Pause{Status: failure.Status, Error: failure.Error(), Attempts: 1, Settings: o.settings}
	o.mu.Unlock()

	if held != nil {
		p.Attempts = held.Attempts + 1
	}

	p.Until = o.now().Add(pauseFor(p.Attempts))

	o.log.Error("spoolbook refused this module's setup; holding every update",
		"status", failure.Status, "code", failure.Code, "error", failure.Error(), "until", p.Until.Format(time.RFC3339))

	if err := PutJSON(ctx, o.kv, pauseKey, p); err != nil {
		o.log.Warn("could not keep the pause", "error", err)
	}

	return p.Until
}

// Ready reports whether the store answers.
func (o *Outbox) Ready(ctx context.Context) error {
	_, err := o.kv.List(ctx, outboxPrefix)

	return err
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}

	return a
}

func sortEntries(entries []Entry) {
	slices.SortFunc(entries, func(a, b Entry) int { return cmp.Compare(a.Seq, b.Seq) })
}

// untimedKey keeps the latest time spoolbook gave a spool's amount without one.
func untimedKey(spool spoolbook.Spool) string {
	sum := sha256.Sum256([]byte(spool.String()))

	return untimedPrefix + hex.EncodeToString(sum[:16])
}

// notBefore is the latest time spoolbook gave an amount of the spool's that
// went without one, zero for none. It is when that arrived, so a newer amount
// from before then would look older than it: it would be left out, or have that
// one's print taken off again.
//
// One that doesn't parse is none, and removed: it would never read any better.
// A store that doesn't answer is an error, as the time may be there.
func (o *Outbox) notBefore(ctx context.Context, spool spoolbook.Spool) (time.Time, error) {
	var mark time.Time

	key := untimedKey(spool)
	switch err := GetJSON(ctx, o.kv, key, &mark); {
	case err == nil:
		return mark, nil
	case errors.Is(err, ErrNotFound):
		return time.Time{}, nil
	case errors.Is(err, ErrUnreadable):
		o.log.Warn("unreadable time of a spool's amount; removed", "spool", spool.String(), "key", key, "error", err)
		_ = o.kv.Delete(ctx, key)

		return time.Time{}, nil
	default:
		return time.Time{}, fmt.Errorf("read %s: %w", key, err)
	}
}

// untimed is u without its times. The print is a copy: u's may be shared.
func untimed(u spoolbook.Update) spoolbook.Update {
	u.At = ""
	if u.Print != nil {
		p := *u.Print
		p.At = ""
		u.Print = &p
	}

	return u
}

// arrived is when the spool's latest amount without a time reached spoolbook,
// from its answer to one: the latest of the amount's time, that of the print
// it came with, and kept, from before. The amount's alone may be older:
// spoolbook leaves it as it was where the print is all that changed the
// amount. A time ahead of spoolbook's clock counts for nothing, kept too: a
// device with a wrong clock set it, and spoolbook would refuse every amount
// sent as of then. So does every time in an answer without a Date.
//
// Zero is for none of them: the spool had that amount already and doesn't say
// since when, as after a weighing, or spoolbook is from before the times. It
// counted nothing as of now then, so the next amount can keep its own time.
//
// An amount the spool had already changes nothing, and its time is of whatever
// set the same one before. That can be a bit early or late for the next
// amount, which the answer has no way to tell.
func arrived(res spoolbook.Result, sent *spoolbook.Print, kept time.Time) time.Time {
	var at time.Time
	// Date has whole seconds, so all of its last one may have passed
	ahead := res.Date.Add(time.Second)
	take := func(t time.Time) {
		if t.Before(ahead) {
			at = later(at, t)
		}
	}

	take(kept)

	// a time that can't be read is zero, as none is
	set, _ := time.Parse(time.RFC3339Nano, res.Spool.RemainingAt)
	take(set)

	if sent == nil {
		return at
	}

	tool := 0
	if sent.Tool != nil {
		tool = *sent.Tool
	}

	var counted time.Time
	for _, p := range res.Spool.Prints {
		// a later count of the same print is this update's only if it asked for one
		if p.Print == sent.Print && p.Tool == tool && (p.Repeat == 0 || sent.Again) {
			counted, _ = time.Parse(time.RFC3339Nano, p.At)
		}
	}

	take(counted)

	return at
}

// send sends one entry. Its amount goes at least as late as the last one that
// went without a time. Spoolbook answers 400 to a time ahead of its clock, so
// an update refused with its times goes again without them: a wrong clock here
// costs the times, not the update. e keeps what was sent, for a retry.
//
// That last one's time is read before anything goes, and nothing goes without
// it: read after, a failure would be too late to try again.
func (o *Outbox) send(ctx context.Context, send Sender, e *Entry) (spoolbook.Result, error) {
	var mark time.Time
	if e.Body.Remaining != nil {
		var err error
		if mark, err = o.notBefore(ctx, e.Spool); err != nil {
			return spoolbook.Result{}, err
		}
	}

	if e.Body.At != "" && !mark.IsZero() {
		if at, err := time.Parse(time.RFC3339Nano, e.Body.At); err != nil || at.Before(mark) {
			e.Body.At = spoolbook.Stamp(mark)
		}
	}

	res, err := send.Send(ctx, e.Spool, e.Body)

	var failure *spoolbook.Error
	if e.Body.At != "" && errors.As(err, &failure) && failure.Status == http.StatusBadRequest {
		o.log.Warn("spoolbook refused an update with its time; sending it without. Check this machine's clock",
			"spool", e.Spool.String(), "at", e.Body.At, "error", failure.Error())

		e.Body = untimed(e.Body)
		res, err = send.Send(ctx, e.Spool, e.Body)
	}

	if err != nil || e.Body.Remaining == nil || e.Body.At != "" {
		return res, err
	}

	o.keepArrived(ctx, e.Spool, res, e.Body.Print, mark)

	return res, nil
}

// keepArrived keeps arrived for notBefore, from the answer to an amount that
// went without a time. kept is what notBefore gave before it went.
func (o *Outbox) keepArrived(ctx context.Context, spool spoolbook.Spool, res spoolbook.Result, print *spoolbook.Print, kept time.Time) {
	at := arrived(res, print, kept)

	var err error
	switch {
	case at.Equal(kept):
	case at.IsZero():
		err = o.kv.Delete(ctx, untimedKey(spool))
	default:
		err = PutJSON(ctx, o.kv, untimedKey(spool), at)
	}

	if err != nil && !errors.Is(err, ErrNotFound) {
		o.log.Warn("could not note when a spool's amount went without a time", "spool", spool.String(), "error", err)
	}
}

// Flush sends what is due, oldest first. A spool whose older entry isn't sent
// yet holds its newer ones back, so an amount left never goes out of order.
// A 429 or a paused queue stops the pass. It answers when to flush again,
// zero for nothing queued.
func (o *Outbox) Flush(ctx context.Context, send Sender) (time.Duration, error) {
	until := func(t time.Time) (time.Duration, error) { return max(t.Sub(o.now()), time.Second), nil }

	o.mu.Lock()
	rate := o.rateUntil
	o.mu.Unlock()

	if rate.After(o.now()) {
		return until(rate)
	}

	paused, err := o.Paused(ctx)
	if err != nil {
		return 0, err
	}

	if paused != nil && paused.Until.After(o.now()) {
		return until(paused.Until)
	}

	entries, err := o.pendingToSend(ctx)
	if err != nil {
		return 0, err
	}

	o.forgetRemovals(entries)

	held := map[spoolbook.Spool]bool{}
	var next time.Time
	soonest := func(t time.Time) {
		if !t.IsZero() && (next.IsZero() || t.Before(next)) {
			next = t
		}
	}

	for i := range entries {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}

		// not a copy: the send may take its times off, for the retry too
		e := &entries[i]

		// it went already, so it holds nothing back
		if due, ok := o.removalDue(*e); ok {
			if !due.After(o.now()) {
				due = o.done(ctx, *e)
			}

			soonest(due)

			continue
		}

		if held[e.Spool] {
			continue
		}

		if e.NotBefore.After(o.now()) {
			held[e.Spool] = true
			soonest(e.NotBefore)

			continue
		}

		res, sendErr := o.send(ctx, send, e)
		if sendErr == nil {
			// taken all the same: sent again, it would answer the same
			if sent, has := e.Body.Remaining, res.Spool.Remaining; sent != nil && has != nil && math.Abs(*sent-*has) > 0.05 {
				o.log.Info("spoolbook has another amount: the spool was weighed, its amount set or a print counted since",
					"spool", e.Spool.String(), "sent", *sent, "at", e.Body.At, "has", *has)
			}

			soonest(o.done(ctx, *e))

			if paused != nil {
				o.log.Info("spoolbook takes updates again")
				_ = o.Resume(ctx)
				paused = nil
			}

			continue
		}

		var failure *spoolbook.Error
		if !errors.As(sendErr, &failure) {
			failure = &spoolbook.Error{Class: spoolbook.Retry, Err: sendErr}
		}

		switch failure.Class {
		case spoolbook.Permanent:
			// sent again, it would be refused again: say so once and drop it
			o.log.Error("spoolbook refused an update; dropped",
				"spool", e.Spool.String(), "status", failure.Status, "code", failure.Code, "error", failure.Error())
			soonest(o.done(ctx, *e))

			continue

		case spoolbook.Pause:
			return until(o.pause(ctx, paused, failure))

		case spoolbook.Missing:
			held[e.Spool] = true
			soonest(o.missing(ctx, *e, failure))

			continue
		}

		held[e.Spool] = true
		wait := Backoff(e.Attempts + 1)
		if failure.Status == http.StatusTooManyRequests {
			wait = max(wait, min(failure.RetryAfter, spoolbook.MaxRetryAfter))
		}

		at := o.retry(ctx, *e, wait, sendErr)
		soonest(at)

		if failure.Status == http.StatusTooManyRequests {
			// the limit is the token's: nothing else goes either
			o.mu.Lock()
			o.rateUntil = o.now().Add(wait)
			o.mu.Unlock()

			return until(o.now().Add(wait))
		}
	}

	if next.IsZero() {
		return 0, nil
	}

	return until(next)
}

// missing keeps an update for a spool spoolbook doesn't know, tried slowly,
// and drops it after MissingFor.
func (o *Outbox) missing(ctx context.Context, e Entry, failure *spoolbook.Error) time.Time {
	since := o.now()
	if e.MissingSince != nil {
		since = *e.MissingSince
	}

	if o.now().Sub(since) >= MissingFor {
		o.log.Error("spoolbook has no such spool; update dropped after a week",
			"spool", e.Spool.String(), "since", since.Format(time.RFC3339))

		return o.done(ctx, e)
	}

	e.MissingSince = &since
	wait := min(max(Backoff(e.Attempts+1), MissingRetry), MissingMax)

	return o.retry(ctx, e, wait, failure)
}

// done removes an entry that went or was dropped, unless a newer one replaced
// it meanwhile. Where the store fails, the entry is remembered (removals), and
// done answers when to call it again. A restart before then sends it again.
func (o *Outbox) done(ctx context.Context, e Entry) time.Time {
	o.mu.Lock()
	defer o.mu.Unlock()

	var held Entry

	err := GetJSON(ctx, o.kv, e.Key, &held)
	if err == nil && held.Seq == e.Seq {
		err = o.kv.Delete(ctx, e.Key)
	}

	if err == nil || errors.Is(err, ErrNotFound) {
		delete(o.removals, e.Key)
		return time.Time{}
	}

	r := o.removals[e.Key]
	r.seq = e.Seq
	r.tries++
	wait := Backoff(r.tries)
	r.next = o.now().Add(wait)
	o.removals[e.Key] = r

	if r.tries == 1 || r.tries%10 == 0 {
		o.log.Warn("could not remove an update that is done; trying again, without sending it",
			"spool", e.Spool.String(), "key", e.Key, "attempt", r.tries, "in", wait.String(), "error", err)
	}

	return r.next
}

// removalDue says whether an entry only has to be removed, and from when.
// forgetRemovals ran before, so it isn't for an older one under the same key.
func (o *Outbox) removalDue(e Entry) (time.Time, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()

	r, ok := o.removals[e.Key]

	return r.next, ok
}

// forgetRemovals keeps only the removals of entries that are still queued.
func (o *Outbox) forgetRemovals(entries []Entry) {
	queued := make(map[string]int64, len(entries))
	for _, e := range entries {
		queued[e.Key] = e.Seq
	}

	o.mu.Lock()
	defer o.mu.Unlock()

	maps.DeleteFunc(o.removals, func(key string, r removal) bool {
		seq, ok := queued[key]
		return !ok || seq != r.seq
	})
}

// retry puts an entry back for later, unless a newer one replaced it. A store
// that doesn't say leaves it as it was, due again after wait all the same.
func (o *Outbox) retry(ctx context.Context, e Entry, wait time.Duration, cause error) time.Time {
	o.mu.Lock()
	defer o.mu.Unlock()

	var held Entry

	err := GetJSON(ctx, o.kv, e.Key, &held)
	if err != nil && !errors.Is(err, ErrNotFound) {
		o.log.Warn("could not keep a failed update", "key", e.Key, "error", err)
		return o.now().Add(wait)
	}

	if err != nil || held.Seq != e.Seq {
		return time.Time{}
	}

	e.Attempts++
	e.NotBefore = o.now().Add(wait)
	e.LastError = cause.Error()
	e.MissingSince = cmp.Or(e.MissingSince, held.MissingSince)

	if e.Attempts == 1 || e.Attempts%10 == 0 {
		o.log.Warn("spoolbook update failed; will retry",
			"spool", e.Spool.String(), "attempt", e.Attempts, "in", wait.String(), "error", cause.Error())
	}

	if err := PutJSON(ctx, o.kv, e.Key, e); err != nil {
		o.log.Warn("could not keep a failed update", "key", e.Key, "error", err)
	}

	return e.NotBefore
}
