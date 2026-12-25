package bridgekit

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

// fakeSender answers from a script, per call, and records what it was sent.
type fakeSender struct {
	answers []error
	sent    []spoolbook.Update
	spools  []spoolbook.Spool
	// during runs inside Send, to change the outbox mid-send
	during func()
	// unchanged answers that spoolbook saved nothing
	unchanged bool
	// dated is the time spoolbook says the spool's amount has
	dated string
	// counted are the prints it says the spool counts
	counted []spoolbook.CountedPrint
	// date is spoolbook's clock as it answers
	date time.Time
}

func (s *fakeSender) Send(_ context.Context, spool spoolbook.Spool, u spoolbook.Update) (spoolbook.Result, error) {
	s.sent = append(s.sent, u)
	s.spools = append(s.spools, spool)

	if s.during != nil {
		s.during()
		s.during = nil
	}

	if len(s.answers) == 0 {
		res := spoolbook.Result{Changed: !s.unchanged}
		res.Spool.RemainingAt, res.Spool.Prints, res.Date = s.dated, s.counted, s.date

		return res, nil
	}

	err := s.answers[0]
	s.answers = s.answers[1:]

	return spoolbook.Result{Changed: err == nil && !s.unchanged}, err
}

func failed(status int, retryAfter time.Duration) error {
	return &spoolbook.Error{Class: spoolbook.Classify(status), Status: status, RetryAfter: retryAfter}
}

var networkDown = &spoolbook.Error{Class: spoolbook.Retry, Err: errors.New("connection refused")}

// remainingDelay is a debounce to hand Remaining.
const remainingDelay = 2 * time.Minute

func newOutbox() (*Outbox, *MemKV, *clock) {
	kv := NewMemKV()
	c := newClock()

	return NewOutbox(kv, quiet, c.now), kv, c
}

func TestBackoff(t *testing.T) {
	t.Parallel()

	cases := map[int]time.Duration{
		1: 30 * time.Second, 2: time.Minute, 3: 2 * time.Minute, 4: 4 * time.Minute,
		7: 32 * time.Minute, 8: time.Hour, 20: time.Hour,
	}
	for attempt, want := range cases {
		if got := Backoff(attempt); got != want {
			t.Errorf("Backoff(%d) = %v, want %v", attempt, got, want)
		}
	}
}

func TestFlushRetryClassification(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		answer    error
		kept      bool
		notBefore time.Duration
	}{
		{"sent", nil, false, 0},
		{"429 honors Retry-After", failed(http.StatusTooManyRequests, 5*time.Minute), true, 5 * time.Minute},
		{"429 short Retry-After takes the backoff", failed(http.StatusTooManyRequests, time.Second), true, 30 * time.Second},
		{"500", failed(500, 0), true, 30 * time.Second},
		{"503", failed(503, 0), true, 30 * time.Second},
		{"409", failed(409, 0), true, 30 * time.Second},
		{"network", networkDown, true, 30 * time.Second},
		{"429 Retry-After capped at an hour", failed(http.StatusTooManyRequests, 5*time.Hour), true, time.Hour},
		{"404 kept, tried slowly", failed(404, 0), true, MissingRetry},
		{"413 dropped", failed(413, 0), false, 0},
		{"422 dropped", failed(422, 0), false, 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			o, _, c := newOutbox()
			ctx := context.Background()
			_ = o.Remaining(ctx, linkTo("s1"), 500, time.Time{}, 0)

			send := &fakeSender{answers: []error{tc.answer}}
			wait, err := o.Flush(ctx, send)
			if err != nil {
				t.Fatal(err)
			}

			left, _ := o.Pending(ctx)
			if (len(left) == 1) != tc.kept {
				t.Fatalf("pending = %+v, kept want %v", left, tc.kept)
			}

			if tc.kept {
				if got := left[0].NotBefore.Sub(c.now()); got != tc.notBefore {
					t.Errorf("next try in %v, want %v", got, tc.notBefore)
				}

				if wait != tc.notBefore || left[0].Attempts != 1 || left[0].LastError == "" {
					t.Errorf("wait=%v entry=%+v", wait, left[0])
				}
			}
		})
	}
}

func TestFlushBacksOffFurtherEachTime(t *testing.T) {
	t.Parallel()

	o, _, c := newOutbox()
	ctx := context.Background()
	_ = o.Remaining(ctx, linkTo("s1"), 500, time.Time{}, 0)
	send := &fakeSender{answers: []error{networkDown, networkDown, networkDown}}

	for _, want := range []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute} {
		_, _ = o.Flush(ctx, send)
		left, _ := o.Pending(ctx)
		if got := left[0].NotBefore.Sub(c.now()); got != want {
			t.Errorf("wait %v, want %v", got, want)
		}
		c.advance(want)
	}

	_, _ = o.Flush(ctx, send)
	if left, _ := o.Pending(ctx); len(left) != 0 || len(send.sent) != 4 {
		t.Errorf("pending %+v after %d sends", left, len(send.sent))
	}
}

func TestFlushWaitsForTheDelay(t *testing.T) {
	t.Parallel()

	o, _, c := newOutbox()
	ctx := context.Background()
	_ = o.Remaining(ctx, linkTo("s1"), 500, time.Time{}, remainingDelay)

	send := &fakeSender{}
	wait, _ := o.Flush(ctx, send)
	if len(send.sent) != 0 || wait != remainingDelay {
		t.Fatalf("sent %d, wait %v", len(send.sent), wait)
	}

	// a newer amount restarts the wait
	c.advance(time.Minute)
	_ = o.Remaining(ctx, linkTo("s1"), 490, time.Time{}, remainingDelay)
	c.advance(time.Minute)
	_, _ = o.Flush(ctx, send)
	if len(send.sent) != 0 {
		t.Fatal("sent before the newer amount's wait")
	}

	c.advance(time.Minute)
	_, _ = o.Flush(ctx, send)
	if len(send.sent) != 1 || *send.sent[0].Remaining != 490 {
		t.Fatalf("sent %+v", send.sent)
	}
}

func TestFlushKeepsEachSpoolInOrder(t *testing.T) {
	t.Parallel()

	o, _, _ := newOutbox()
	ctx := context.Background()
	p := spoolbook.Print{Print: PrintID("p", "j", time.Time{}, "0"), Grams: 10}
	_ = o.Print(ctx, linkTo("s1"), 790, time.Time{}, p, time.Time{})
	_ = o.Remaining(ctx, linkTo("s1"), 780, time.Time{}, 0)
	_ = o.Remaining(ctx, linkTo("s2"), 300, time.Time{}, 0)

	// the print fails: s1's newer amount waits behind it, s2 goes
	send := &fakeSender{answers: []error{failed(503, 0)}}
	_, _ = o.Flush(ctx, send)

	if len(send.sent) != 2 || send.spools[0] != linkTo("s1") || send.sent[0].Print == nil || send.spools[1] != linkTo("s2") {
		t.Fatalf("sent %+v to %+v", send.sent, send.spools)
	}

	left, _ := o.Pending(ctx)
	if len(left) != 2 || left[0].Body.Print == nil || *left[1].Body.Remaining != 780 {
		t.Fatalf("pending %+v", left)
	}
}

func TestFlushKeepsAnEntryReplacedWhileSending(t *testing.T) {
	t.Parallel()

	o, _, _ := newOutbox()
	ctx := context.Background()
	_ = o.Remaining(ctx, linkTo("s1"), 500, time.Time{}, 0)

	send := &fakeSender{during: func() { _ = o.Remaining(ctx, linkTo("s1"), 450, time.Time{}, 0) }}
	_, _ = o.Flush(ctx, send)

	left, _ := o.Pending(ctx)
	if len(left) != 1 || *left[0].Body.Remaining != 450 {
		t.Fatalf("pending %+v", left)
	}
}

func TestOutboxSurvivesARestart(t *testing.T) {
	t.Parallel()

	o, kv, c := newOutbox()
	ctx := context.Background()
	_ = o.Print(ctx, linkTo("s1"), 790, time.Time{}, spoolbook.Print{Print: PrintID("p", "j", time.Time{}, "0"), Grams: 10}, time.Time{})

	// a new process over the same store: entries kept, order still rising
	o = NewOutbox(kv, quiet, c.now)
	_ = o.Remaining(ctx, linkTo("s2"), 100, time.Time{}, 0)

	left, _ := o.Pending(ctx)
	if len(left) != 2 || left[0].Body.Print == nil || left[1].Seq <= left[0].Seq {
		t.Fatalf("pending %+v", left)
	}

	send := &fakeSender{}
	_, _ = o.Flush(ctx, send)
	if len(send.sent) != 2 {
		t.Fatalf("sent %d", len(send.sent))
	}

	if left, _ := o.Pending(ctx); len(left) != 0 {
		t.Fatalf("pending %+v", left)
	}
}

func TestPrintIsKeptOncePerID(t *testing.T) {
	t.Parallel()

	o, _, _ := newOutbox()
	ctx := context.Background()
	p := spoolbook.Print{Print: PrintID("p", "j", time.Time{}, "0"), Grams: 10}
	_ = o.Print(ctx, linkTo("s1"), 790, time.Time{}, p, time.Time{})
	_ = o.Print(ctx, linkTo("s1"), 790, time.Time{}, p, time.Time{})

	if left, _ := o.Pending(ctx); len(left) != 1 {
		t.Fatalf("pending %+v", left)
	}
}

func TestPauseHoldsTheQueueUntilASendWorks(t *testing.T) {
	t.Parallel()

	for _, status := range []int{401, 403, 302} {
		o, _, c := newOutbox()
		ctx := context.Background()
		_ = o.Remaining(ctx, linkTo("s1"), 500, time.Time{}, 0)
		_ = o.Remaining(ctx, linkTo("s2"), 300, time.Time{}, 0)

		send := &fakeSender{answers: []error{failed(status, 0)}}
		wait, err := o.Flush(ctx, send)
		if err != nil {
			t.Fatal(err)
		}

		// the pass stops: s2 wasn't tried, nothing dropped, the pause shows
		if len(send.sent) != 1 || wait != PauseBase {
			t.Fatalf("%d: sent %d, wait %v", status, len(send.sent), wait)
		}

		if left, _ := o.Pending(ctx); len(left) != 2 {
			t.Fatalf("%d: pending %+v", status, left)
		}

		p, _ := o.Paused(ctx)
		if p == nil || p.Status != status || p.Error == "" {
			t.Fatalf("%d: pause %+v", status, p)
		}

		// still paused: nothing goes
		c.advance(PauseBase / 2)
		_, _ = o.Flush(ctx, send)
		if len(send.sent) != 1 {
			t.Fatalf("%d: sent while paused", status)
		}

		// refused again: a longer pause
		c.advance(PauseBase)
		send.answers = []error{failed(status, 0)}
		if wait, _ = o.Flush(ctx, send); wait != 2*PauseBase {
			t.Fatalf("%d: second pause %v", status, wait)
		}

		// then it works: the pause lifts and everything goes
		c.advance(2 * PauseBase)
		_, _ = o.Flush(ctx, send)
		if left, _ := o.Pending(ctx); len(left) != 0 {
			t.Fatalf("%d: pending %+v", status, left)
		}

		if p, _ := o.Paused(ctx); p != nil {
			t.Fatalf("%d: still paused", status)
		}
	}
}

func TestPauseCapsAtSixHours(t *testing.T) {
	t.Parallel()

	if pauseFor(1) != PauseBase || pauseFor(3) != 4*PauseBase || pauseFor(10) != PauseMax {
		t.Errorf("pauseFor: %v %v %v", pauseFor(1), pauseFor(3), pauseFor(10))
	}
}

func TestPauseKeptUnderTheSameSettings(t *testing.T) {
	t.Parallel()

	o, kv, c := newOutbox()
	ctx := context.Background()
	same := SettingsHash("https://s.example", "lib", "tok")
	_ = o.UseSettings(ctx, same)
	_ = o.Remaining(ctx, linkTo("s1"), 500, time.Time{}, 0)
	_, _ = o.Flush(ctx, &fakeSender{answers: []error{failed(401, 0)}})

	// a restart with the same settings: still paused, same wait
	o = NewOutbox(kv, quiet, c.now)
	_ = o.UseSettings(ctx, same)
	p, _ := o.Paused(ctx)
	if p == nil || p.Attempts != 1 {
		t.Fatalf("pause = %+v", p)
	}

	send := &fakeSender{}
	_, _ = o.Flush(ctx, send)
	if len(send.sent) != 0 {
		t.Fatal("sent while paused")
	}

	// new settings lift it
	_ = o.UseSettings(ctx, SettingsHash("https://s.example", "lib", "new token"))
	_, _ = o.Flush(ctx, send)
	if len(send.sent) != 1 {
		t.Fatalf("sent %d after new settings", len(send.sent))
	}
}

func TestActivePause(t *testing.T) {
	t.Parallel()

	o, _, c := newOutbox()
	ctx := context.Background()
	_ = o.Remaining(ctx, linkTo("s1"), 500, time.Time{}, 0)
	_, _ = o.Flush(ctx, &fakeSender{answers: []error{failed(403, 0)}})

	if p, _ := o.Active(ctx); p == nil {
		t.Fatal("not active while waiting")
	}

	// the wait is over and the update still waits: still active
	c.advance(PauseBase)
	if p, _ := o.Active(ctx); p == nil {
		t.Fatal("not active with updates waiting")
	}

	// nothing waiting any more: no notice
	_ = o.kv.Delete(ctx, remainingKey(linkTo("s1")))
	if p, _ := o.Active(ctx); p != nil {
		t.Fatalf("active = %+v", p)
	}
}

func TestMissingClockSurvivesANewerUpdate(t *testing.T) {
	t.Parallel()

	o, _, c := newOutbox()
	ctx := context.Background()
	_ = o.Remaining(ctx, linkTo("s1"), 500, time.Time{}, 0)
	_, _ = o.Flush(ctx, &fakeSender{answers: []error{failed(404, 0)}})
	first, _ := o.Pending(ctx)

	c.advance(time.Minute)
	_ = o.Remaining(ctx, linkTo("s1"), 490, time.Time{}, 0)
	left, _ := o.Pending(ctx)
	if left[0].MissingSince == nil || !left[0].MissingSince.Equal(*first[0].MissingSince) {
		t.Fatalf("missing since %v, was %v", left[0].MissingSince, first[0].MissingSince)
	}

	// a print for the spool keeps it too
	_ = o.Print(ctx, linkTo("s1"), 480, time.Time{}, spoolbook.Print{Print: PrintID("p", "j", time.Time{}, "0")}, time.Time{})
	left, _ = o.Pending(ctx)
	if len(left) != 1 || left[0].MissingSince == nil {
		t.Fatalf("pending %+v", left)
	}
}

// busyKV refuses the next read under outbox/, as Connect's store does while
// its slots are taken.
type busyKV struct {
	KV
	busy bool
}

func (k *busyKV) Get(ctx context.Context, key string) ([]byte, error) {
	if k.busy && strings.HasPrefix(key, outboxPrefix) {
		k.busy = false
		return nil, errors.New("busy")
	}

	return k.KV.Get(ctx, key)
}

// What is queued already is kept when the store doesn't say what that is, and
// whoever queues hears it.
func TestBusyStoreReplacesNothing(t *testing.T) {
	t.Parallel()

	_, mem, c := newOutbox()
	kv := &busyKV{KV: mem}
	o := NewOutbox(kv, quiet, c.now)
	ctx := context.Background()
	stamp := func(d time.Duration) string { return spoolbook.Stamp(c.now().Add(d)) }
	s1, s2 := linkTo("s1"), linkTo("s2")
	_ = o.Remaining(ctx, s1, 500, time.Time{}, 0)
	_ = o.Tool(ctx, s2, &spoolbook.Loaded{Printer: "new", At: stamp(0)}, nil)

	for name, queue := range map[string]func() error{
		"amount": func() error { return o.Remaining(ctx, s1, 490, time.Time{}, 0) },
		"print": func() error {
			return o.Print(ctx, s1, 480, time.Time{}, spoolbook.Print{Print: PrintID("p", "j", time.Time{}, "0")}, time.Time{})
		},
		"an older load": func() error {
			return o.Tool(ctx, s2, &spoolbook.Loaded{Printer: "old", At: stamp(-time.Hour)}, nil)
		},
	} {
		kv.busy = true
		if err := queue(); err == nil {
			t.Errorf("%s: no error", name)
		}
	}

	left, _ := o.Pending(ctx)
	if len(left) != 2 || *left[0].Body.Remaining != 500 || left[1].Body.Loaded.Printer != "new" {
		t.Fatalf("pending %+v", left)
	}

	// one that can't be read is replaced
	_ = mem.Put(ctx, remainingKey(s1), []byte("{"))
	if err := o.Remaining(ctx, s1, 490, time.Time{}, 0); err != nil {
		t.Error(err)
	}
}

// stuckKV refuses the next reads or deletes of a queued update.
type stuckKV struct {
	KV
	gets, deletes int
}

func (k *stuckKV) Get(ctx context.Context, key string) ([]byte, error) {
	if k.gets > 0 && strings.HasPrefix(key, outboxPrefix) {
		k.gets--
		return nil, errors.New("busy")
	}

	return k.KV.Get(ctx, key)
}

func (k *stuckKV) Delete(ctx context.Context, key string) error {
	if k.deletes > 0 && strings.HasPrefix(key, outboxPrefix) {
		k.deletes--
		return errors.New("busy")
	}

	return k.KV.Delete(ctx, key)
}

// An update went, or was refused for good, and the store doesn't let it be
// removed. It isn't sent again: only the removal is tried again, with backoff,
// and nothing waits for it.
func TestDoneUpdateIsNotSentAgain(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		stuck   stuckKV
		answers []error
	}{
		"the read fails":             {stuckKV{gets: 1}, nil},
		"the delete fails":           {stuckKV{deletes: 1}, nil},
		"the read, of a refused one": {stuckKV{gets: 1}, []error{failed(422, 0), nil}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, mem, c := newOutbox()
			kv := &stuckKV{KV: mem}
			o := NewOutbox(kv, quiet, c.now)
			ctx := context.Background()
			s1, s2 := linkTo("s1"), linkTo("s2")
			_ = o.Remaining(ctx, s1, 480, c.now(), 0)
			_ = o.Remaining(ctx, s2, 300, c.now(), 0)

			send := &fakeSender{answers: tc.answers, during: func() { kv.gets, kv.deletes = tc.stuck.gets, tc.stuck.deletes }}
			wait, err := o.Flush(ctx, send)
			if err != nil || wait != Backoff(1) || len(send.sent) != 2 {
				t.Fatalf("again in %v, %v, sent %d", wait, err, len(send.sent))
			}

			// what comes later for the spool goes at once
			c.advance(time.Second)
			_ = o.Tool(ctx, s1, &spoolbook.Loaded{Printer: "p", At: spoolbook.Stamp(c.now())}, nil)
			if wait, _ := o.Flush(ctx, send); wait != Backoff(1)-time.Second || len(send.sent) != 3 || send.sent[2].Loaded == nil {
				t.Fatalf("again in %v, sent %+v", wait, send.sent)
			}

			// it fails once more
			c.advance(wait)
			kv.deletes = 1
			if wait, _ := o.Flush(ctx, send); wait != Backoff(2) {
				t.Errorf("again in %v after two tries", wait)
			}

			c.advance(Backoff(2))
			wait, err = o.Flush(ctx, send)
			left, _ := o.Pending(ctx)
			if err != nil || wait != 0 || len(left) != 0 || len(send.sent) != 3 || len(o.removals) != 0 {
				t.Errorf("again in %v, %v, pending %+v, sent %d, remembers %v", wait, err, left, len(send.sent), o.removals)
			}
		})
	}
}

// A newer amount took the place of one that couldn't be removed: it is sent,
// at once. What isn't queued any more isn't remembered.
func TestDoneUpdateIsReplaced(t *testing.T) {
	t.Parallel()

	_, mem, c := newOutbox()
	kv := &stuckKV{KV: mem}
	o := NewOutbox(kv, quiet, c.now)
	ctx := context.Background()
	at := c.now()
	_ = o.Remaining(ctx, linkTo("s1"), 480, at, 0)
	_ = o.Remaining(ctx, linkTo("s2"), 300, at, 0)

	send := &fakeSender{during: func() { kv.deletes = 2 }}
	_, _ = o.Flush(ctx, send)
	if len(o.removals) != 2 {
		t.Fatalf("remembers %v", o.removals)
	}

	c.advance(time.Second)
	_ = o.Remaining(ctx, linkTo("s1"), 466, c.now(), 0)
	_ = mem.Delete(ctx, remainingKey(linkTo("s2")))
	wait, err := o.Flush(ctx, send)
	wantSent(t, send, "s1 480 "+spoolbook.Stamp(at), "s2 300 "+spoolbook.Stamp(at), "s1 466 "+spoolbook.Stamp(c.now()))

	left, _ := o.Pending(ctx)
	if err != nil || wait != 0 || len(left) != 0 || len(o.removals) != 0 {
		t.Errorf("again in %v, %v, pending %+v, remembers %v", wait, err, left, o.removals)
	}
}

func TestResumeLiftsAPause(t *testing.T) {
	t.Parallel()

	o, _, _ := newOutbox()
	ctx := context.Background()
	_ = o.Remaining(ctx, linkTo("s1"), 500, time.Time{}, 0)
	_, _ = o.Flush(ctx, &fakeSender{answers: []error{failed(401, 0)}})

	if err := o.Resume(ctx); err != nil {
		t.Fatal(err)
	}

	send := &fakeSender{}
	_, _ = o.Flush(ctx, send)
	if len(send.sent) != 1 {
		t.Fatalf("sent %d after Resume", len(send.sent))
	}
}

func TestMissingSpoolIsDroppedAfterAWeek(t *testing.T) {
	t.Parallel()

	o, _, c := newOutbox()
	ctx := context.Background()
	_ = o.Remaining(ctx, linkTo("s1"), 500, time.Time{}, 0)
	_ = o.Remaining(ctx, linkTo("s2"), 300, time.Time{}, 0)

	send := &fakeSender{}
	for range 200 {
		send.answers = []error{failed(404, 0)}
		wait, _ := o.Flush(ctx, send)

		left, _ := o.Pending(ctx)
		if len(left) == 0 || left[0].Spool != linkTo("s1") {
			break
		}

		if wait < MissingRetry || wait > MissingMax {
			t.Fatalf("missing retry in %v", wait)
		}

		c.advance(wait)
	}

	left, _ := o.Pending(ctx)
	if len(left) != 0 {
		t.Fatalf("pending %+v", left)
	}

	if c.now().Sub(newClock().now()) < MissingFor {
		t.Errorf("dropped after %v", c.now().Sub(newClock().now()))
	}
}

func TestRateLimitStopsThePass(t *testing.T) {
	t.Parallel()

	o, _, c := newOutbox()
	ctx := context.Background()
	_ = o.Remaining(ctx, linkTo("s1"), 500, time.Time{}, 0)
	_ = o.Remaining(ctx, linkTo("s2"), 300, time.Time{}, 0)

	send := &fakeSender{answers: []error{failed(429, 2*time.Minute)}}
	wait, _ := o.Flush(ctx, send)
	if len(send.sent) != 1 || wait != 2*time.Minute {
		t.Fatalf("sent %d, wait %v", len(send.sent), wait)
	}

	// s2 isn't sent before the limit lifts either
	c.advance(time.Minute)
	_, _ = o.Flush(ctx, send)
	if len(send.sent) != 1 {
		t.Fatal("sent during the rate limit")
	}

	c.advance(time.Minute)
	_, _ = o.Flush(ctx, send)
	if len(send.sent) != 3 {
		t.Fatalf("sent %d after the limit", len(send.sent))
	}
}

func TestCorruptRecordIsMovedAside(t *testing.T) {
	t.Parallel()

	o, kv, _ := newOutbox()
	ctx := context.Background()
	_ = kv.Put(ctx, outboxPrefix+"r/garbage", []byte("{not json"))
	_ = o.Remaining(ctx, linkTo("s1"), 500, time.Time{}, 0)

	send := &fakeSender{}
	if _, err := o.Flush(ctx, send); err != nil {
		t.Fatal(err)
	}

	if len(send.sent) != 1 {
		t.Fatalf("sent %d", len(send.sent))
	}

	if raw, err := kv.Get(ctx, badPrefix+outboxPrefix+"r/garbage"); err != nil || string(raw) != "{not json" {
		t.Errorf("quarantined %q, %v", raw, err)
	}

	if _, err := kv.Get(ctx, outboxPrefix+"r/garbage"); err != ErrNotFound {
		t.Errorf("still queued: %v", err)
	}
}

func TestToolKeepsEveryUnloadAndTheLatestLoad(t *testing.T) {
	t.Parallel()

	o, _, _ := newOutbox()
	ctx := context.Background()
	on := func(tool int, at string) *spoolbook.Loaded {
		return &spoolbook.Loaded{Printer: "xl", Tool: tool, At: at}
	}
	off := func(tool int, at string) *spoolbook.Unloaded {
		return &spoolbook.Unloaded{Printer: "xl", Tool: tool, At: at}
	}

	if err := o.Tool(ctx, linkTo("s1"), on(0, "2026-12-06T21:00:00.000Z"), off(0, "2026-12-06T21:00:00.000Z")); err == nil {
		t.Error("both loaded and unloaded taken")
	}

	if err := o.Tool(ctx, linkTo("s1"), nil, nil); err == nil {
		t.Error("neither loaded nor unloaded taken")
	}

	// while spoolbook holds s1 on tool 0: off 0, on 1, off 1. All three go,
	// in that order, so tool 0 is cleared too.
	_ = o.Tool(ctx, linkTo("s1"), nil, off(0, "2026-12-06T21:01:00.000Z"))
	_ = o.Tool(ctx, linkTo("s1"), on(1, "2026-12-06T21:01:00.000Z"), nil)
	_ = o.Tool(ctx, linkTo("s1"), nil, off(1, "2026-12-06T21:02:00.000Z"))

	// a replayed, older load doesn't replace the queued one
	_ = o.Tool(ctx, linkTo("s1"), on(0, "2026-12-06T20:00:00.000Z"), nil)

	send := &fakeSender{}
	_, _ = o.Flush(ctx, send)
	if len(send.sent) != 3 ||
		send.sent[0].Unloaded == nil || send.sent[0].Unloaded.Tool != 0 ||
		send.sent[1].Loaded == nil || send.sent[1].Loaded.Tool != 1 ||
		send.sent[2].Unloaded == nil || send.sent[2].Unloaded.Tool != 1 {
		t.Fatalf("sent %+v", send.sent)
	}

	// a later load replaces a queued one
	_ = o.Tool(ctx, linkTo("s1"), on(0, "2026-12-06T22:00:00.000Z"), nil)
	_ = o.Tool(ctx, linkTo("s1"), on(2, "2026-12-06T22:01:00.000Z"), nil)
	left, _ := o.Pending(ctx)
	if len(left) != 1 || left[0].Body.Loaded.Tool != 2 {
		t.Fatalf("pending %+v", left)
	}
}

func TestToolWaitsBehindAMissingSpool(t *testing.T) {
	t.Parallel()

	o, _, c := newOutbox()
	ctx := context.Background()
	_ = o.Tool(ctx, linkTo("s1"), &spoolbook.Loaded{Printer: "xl", Tool: 0, At: "2026-12-06T21:00:00.000Z"}, nil)
	_, _ = o.Flush(ctx, &fakeSender{answers: []error{failed(404, 0)}})
	first, _ := o.Pending(ctx)

	// a newer load for the spool keeps its 404 clock
	c.advance(time.Minute)
	_ = o.Tool(ctx, linkTo("s1"), &spoolbook.Loaded{Printer: "xl", Tool: 1, At: "2026-12-06T21:01:00.000Z"}, nil)
	left, _ := o.Pending(ctx)
	if len(left) != 1 || left[0].MissingSince == nil || !left[0].MissingSince.Equal(*first[0].MissingSince) ||
		!left[0].NotBefore.Equal(first[0].NotBefore) {
		t.Fatalf("pending %+v, was %+v", left, first)
	}

	// an unload queued after it waits behind it
	_ = o.Tool(ctx, linkTo("s1"), nil, &spoolbook.Unloaded{Printer: "xl", Tool: 1, At: "2026-12-06T21:02:00.000Z"})
	send := &fakeSender{}
	_, _ = o.Flush(ctx, send)
	if len(send.sent) != 0 {
		t.Fatalf("sent %+v while the spool is held", send.sent)
	}
}

// A read of the queue (the status) never writes: only the sender moves aside
// a record it can't read.
func TestPendingDoesNotMoveAnUnreadableRecord(t *testing.T) {
	t.Parallel()

	o, kv, _ := newOutbox()
	ctx := context.Background()
	_ = kv.Put(ctx, outboxPrefix+"r/garbage", []byte("{not json"))

	if _, err := o.Pending(ctx); err != nil {
		t.Fatal(err)
	}

	if _, err := kv.Get(ctx, outboxPrefix+"r/garbage"); err != nil {
		t.Errorf("a read moved it: %v", err)
	}

	if _, err := kv.Get(ctx, badPrefix+outboxPrefix+"r/garbage"); err != ErrNotFound {
		t.Errorf("a read wrote bad/: %v", err)
	}
}

func TestFinishedKeepsTheLatestPerSpool(t *testing.T) {
	t.Parallel()

	o, _, _ := newOutbox()
	ctx := context.Background()

	for _, f := range []bool{true, false, true} {
		if err := o.Finished(ctx, linkTo("s1"), f); err != nil {
			t.Fatal(err)
		}
	}

	if err := o.Finished(ctx, linkTo("s2"), true); err != nil {
		t.Fatal(err)
	}

	entries, err := o.Pending(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if len(entries) != 2 {
		t.Fatalf("%d entries, want one per spool", len(entries))
	}

	for _, e := range entries {
		if e.Body.Finished == nil || !*e.Body.Finished || e.Body.Remaining != nil {
			t.Fatalf("entry %+v", e)
		}
	}
}

// sentAt is each update sent, as spool, grams and time, then its print's.
func sentAt(send *fakeSender) []string {
	out := make([]string, 0, len(send.sent))
	for i, u := range send.sent {
		line := fmt.Sprintf("%s %v %s", send.spools[i].Spool, *u.Remaining, u.At)
		if u.Print != nil {
			line += " print " + u.Print.At
		}

		out = append(out, line)
	}

	return out
}

func wantSent(t *testing.T, send *fakeSender, want ...string) {
	t.Helper()

	if got := sentAt(send); !slices.Equal(got, want) {
		t.Fatalf("sent\n%q, want\n%q", got, want)
	}
}

func TestUpdatesKeepTheirTimeUntilSent(t *testing.T) {
	t.Parallel()

	o, kv, c := newOutbox()
	ctx := context.Background()
	cet := time.FixedZone("CET", 3600)

	// happened before they were queued
	_ = o.Remaining(ctx, linkTo("s1"), 500, time.Date(2026, 11, 19, 10, 30, 0, 0, cet), 0)
	_ = o.Print(ctx, linkTo("s2"), 300, time.Date(2026, 11, 19, 9, 45, 0, 250e6, time.UTC),
		spoolbook.Print{Print: PrintID("p", "j", time.Time{}, "0"), Grams: 10}, time.Date(2026, 11, 19, 10, 40, 0, 0, cet))

	// an outage: tried again for hours, and a restart in the middle
	down := &fakeSender{}
	for range 6 {
		down.answers = []error{networkDown, failed(503, 0)}
		wait, err := o.Flush(ctx, down)
		if err != nil {
			t.Fatal(err)
		}

		c.advance(wait)
		o = NewOutbox(kv, quiet, c.now)
	}

	send := &fakeSender{}
	_, _ = o.Flush(ctx, send)
	wantSent(t, send, "s1 500 2026-11-19T09:30:00.000Z", "s2 300 2026-11-19T09:45:00.250Z print 2026-11-19T09:40:00.000Z")
}

func TestReplacedAmountTakesTheNewerTime(t *testing.T) {
	t.Parallel()

	o, _, c := newOutbox()
	ctx := context.Background()
	first := c.now()
	c.advance(time.Hour)
	second := c.now()
	c.advance(time.Hour)

	_ = o.Remaining(ctx, linkTo("s1"), 500, first, 0)
	_ = o.Remaining(ctx, linkTo("s1"), 490, second, 0)
	// a print takes the place of an amount queued before it
	_ = o.Remaining(ctx, linkTo("s2"), 300, first, 0)
	_ = o.Print(ctx, linkTo("s2"), 280, second, spoolbook.Print{Print: PrintID("p", "j", time.Time{}, "0"), Grams: 20}, second)

	send := &fakeSender{}
	_, _ = o.Flush(ctx, send)
	wantSent(t, send, "s1 490 2026-11-19T11:00:00.000Z", "s2 280 2026-11-19T11:00:00.000Z print 2026-11-19T11:00:00.000Z")
}

// Spoolbook refuses a time ahead of its clock, and a year 1 would lose to
// everything.
func TestNoTimeOrALaterOneIsNow(t *testing.T) {
	t.Parallel()

	o, _, c := newOutbox()
	ctx := context.Background()
	_ = o.Remaining(ctx, linkTo("s1"), 500, time.Time{}, 0)
	_ = o.Remaining(ctx, linkTo("s2"), 300, c.now().Add(time.Hour), 0)

	send := &fakeSender{}
	_, _ = o.Flush(ctx, send)
	wantSent(t, send, "s1 500 2026-11-19T10:00:00.000Z", "s2 300 2026-11-19T10:00:00.000Z")
}

// A print 0.3.8 queued has no time, so spoolbook dates it as it arrives.
// A newer amount from before then would look older than it, so it takes that
// time; it still doesn't go over a later weighing.
func TestUpdateQueuedWithoutATimeGoesWithout(t *testing.T) {
	t.Parallel()

	o, kv, c := newOutbox()
	ctx := context.Background()

	id := PrintID("p", "old", time.Time{}, "0")
	old := fmt.Sprintf(`{"key":%q,"spool":{"brand":"prusament","filament":"pla","spool":"s1"},`+
		`"body":{"remaining":500,"print":{"print":%q,"date":"2026-11-19","grams":20}},"seq":0,"attempts":2,`+
		`"not_before":"2026-11-19T09:00:00Z"}`, printKey(id), id)
	if err := kv.Put(ctx, printKey(id), []byte(old)); err != nil {
		t.Fatal(err)
	}

	happened := c.now()
	c.advance(time.Hour)
	_ = o.Remaining(ctx, linkTo("s1"), 490, happened, remainingDelay)
	_ = o.Remaining(ctx, linkTo("s2"), 300, happened, 0)

	// the one behind it goes later, after a restart
	dated := c.now().Add(3 * time.Second)
	send := &fakeSender{dated: spoolbook.Stamp(dated), date: dated}
	wait, _ := o.Flush(ctx, send)
	c.advance(wait)
	o = NewOutbox(kv, quiet, c.now)
	_, _ = o.Flush(ctx, send)
	wantSent(t, send, "s1 500  print ", "s2 300 2026-11-19T10:00:00.000Z", "s1 490 "+spoolbook.Stamp(dated))

	// one from before it went, queued only now: a print that settled late,
	// which ended when it did
	c.advance(5 * time.Hour)
	p := spoolbook.Print{Print: PrintID("p", "late", time.Time{}, "0"), Grams: 10}
	_ = o.Print(ctx, linkTo("s1"), 480, happened, p, happened)
	send = &fakeSender{}
	_, _ = o.Flush(ctx, send)
	wantSent(t, send, "s1 480 "+spoolbook.Stamp(dated)+" print "+spoolbook.Stamp(happened))

	// one from after has its own time
	after := dated.Add(time.Millisecond)
	_ = o.Remaining(ctx, linkTo("s1"), 470, after, 0)
	send = &fakeSender{}
	_, _ = o.Flush(ctx, send)
	wantSent(t, send, "s1 470 "+spoolbook.Stamp(after))
}

// The amount behind an update without a time is replaced while that one is
// being sent: the new one is from before it arrived too.
func TestAmountReplacedDuringASendWithoutATime(t *testing.T) {
	t.Parallel()

	o, kv, c := newOutbox()
	ctx := context.Background()
	id := PrintID("p", "old", time.Time{}, "0")
	r := 500.0
	_ = PutJSON(ctx, kv, printKey(id), Entry{
		Key: printKey(id), Spool: linkTo("s1"), Body: spoolbook.Update{Remaining: &r, Print: &spoolbook.Print{Print: id}},
	})
	_ = o.Remaining(ctx, linkTo("s1"), 490, c.now(), 0)

	at := "2026-11-19T10:00:01.000Z"
	send := &fakeSender{dated: at, date: c.now().Add(time.Second), during: func() {
		_ = o.Remaining(ctx, linkTo("s1"), 480, c.now(), 0)
		c.advance(time.Second)
	}}
	_, _ = o.Flush(ctx, send)
	_, _ = o.Flush(ctx, send)
	wantSent(t, send, "s1 500  print ", "s1 490 "+at, "s1 480 "+at)
}

// A 20 g print goes without a time, then a 10 g one that ended at 9:30: its
// amount goes as of when the first arrived, by whichever time the answer has,
// or spoolbook takes the 20 g off again.
func TestAmountAfterAPrintWithoutATime(t *testing.T) {
	t.Parallel()

	id, other := PrintID("p", "old", time.Time{}, "1"), PrintID("p", "other", time.Time{}, "0")
	at := func(clock string) string { return "2026-11-19T" + clock + ".000Z" }

	noTool := new(-1)
	cases := []struct {
		name   string
		dated  string
		prints []spoolbook.CountedPrint
		again  bool
		// tool is the print's, nil for tool 1 and noTool for none
		tool *int
		want string
	}{
		{name: "both", dated: at("10:00:00"), prints: []spoolbook.CountedPrint{{Print: id, Tool: 1, At: at("10:00:00")}}, want: at("10:00:00")},
		{name: "the amount's is older", dated: at("08:00:00"), prints: []spoolbook.CountedPrint{{Print: id, Tool: 1, At: at("10:00:00")}}, want: at("10:00:00")},
		{name: "only the print's", prints: []spoolbook.CountedPrint{{Print: id, Tool: 1, At: at("10:00:00")}}, want: at("10:00:00")},
		{name: "counted before, its amount set again", dated: at("10:00:00"), prints: []spoolbook.CountedPrint{{Print: id, Tool: 1, At: at("09:45:00")}}, want: at("10:00:00")},
		{name: "counted before, nothing changed", dated: at("08:00:00"), prints: []spoolbook.CountedPrint{{Print: id, Tool: 1, At: at("09:45:00")}}, want: at("09:45:00")},
		{name: "among others", dated: at("08:00:00"), prints: []spoolbook.CountedPrint{
			{Print: other, Tool: 1, At: at("09:50:00")},
			{Print: id, Tool: 1, At: at("09:45:00")},
			{Print: id, Tool: 1, Repeat: 2, At: at("09:51:00")},
			{Print: id, At: at("09:52:00")},
			{Print: other, Tool: 1, At: at("09:53:00")},
		}, want: at("09:45:00")},
		{name: "sent as printed again", again: true, prints: []spoolbook.CountedPrint{
			{Print: id, Tool: 1, At: at("09:00:00")},
			{Print: id, Tool: 1, Repeat: 2, At: at("10:00:00")},
		}, want: at("10:00:00")},
		{name: "not in the answer", dated: at("10:00:00"), prints: []spoolbook.CountedPrint{{Print: other, Tool: 1, At: at("10:01:00")}}, want: at("10:00:00")},
		{name: "a print that doesn't say when", dated: at("10:00:00"), prints: []spoolbook.CountedPrint{{Print: id, Tool: 1}}, want: at("10:00:00")},
		{name: "on tool 0", tool: new(0), dated: at("08:00:00"), prints: []spoolbook.CountedPrint{{Print: id, At: at("10:00:00")}}, want: at("10:00:00")},
		{name: "on no tool", tool: noTool, dated: at("08:00:00"), prints: []spoolbook.CountedPrint{{Print: id, At: at("10:00:00")}}, want: at("10:00:00")},
		{name: "neither", prints: []spoolbook.CountedPrint{{Print: id, Tool: 1}, {Print: other, Tool: 1, At: at("10:00:00")}}, want: at("09:30:00")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			o, kv, c := newOutbox()
			ctx := context.Background()
			r, tool := 480.0, tc.tool
			switch tool {
			case nil:
				tool = new(1)
			case noTool:
				tool = nil
			}

			_ = PutJSON(ctx, kv, printKey(id), Entry{
				Key: printKey(id), Spool: linkTo("s1"),
				Body: spoolbook.Update{Remaining: &r, Print: &spoolbook.Print{Print: id, Tool: tool, Grams: 20, Again: tc.again}},
			})
			ended := c.now().Add(-30 * time.Minute)
			_ = o.Print(ctx, linkTo("s1"), 470, ended, spoolbook.Print{Print: PrintID("p", "next", time.Time{}, "1"), Grams: 10}, ended)

			send := &fakeSender{dated: tc.dated, counted: tc.prints, date: c.now()}
			_, _ = o.Flush(ctx, send)
			wantSent(t, send, "s1 480  print ", "s1 470 "+tc.want+" print "+at("09:30:00"))
		})
	}
}

// A time ahead of spoolbook's clock, from a device whose own is wrong, is never
// kept: every amount sent as of it would be refused until then. One that was
// kept all the same goes with the first answer.
func TestTimeAheadOfSpoolbooksClockIsNotKept(t *testing.T) {
	t.Parallel()

	now := newClock().now()
	id := PrintID("p", "j", time.Time{}, "0")
	ahead, arrival := now.Add(48*time.Hour), now.Add(700*time.Millisecond)
	counted := []spoolbook.CountedPrint{{Print: id, At: spoolbook.Stamp(arrival)}}

	cases := []struct {
		name string
		// kept is what an earlier answer left
		kept    time.Time
		answers []error
		dated   time.Time
		counted []spoolbook.CountedPrint
		date    time.Time
		// before is what an amount from a minute before goes as of
		before time.Time
	}{
		{name: "the amount set, refused with the time kept", kept: ahead, answers: []error{failed(400, 0)}, dated: arrival, counted: counted, date: now, before: arrival},
		{name: "only the print counted, refused with the time kept", kept: ahead, answers: []error{failed(400, 0)}, dated: ahead, counted: counted, date: now, before: arrival},
		{name: "the network failed in between", kept: ahead, answers: []error{failed(400, 0), networkDown}, dated: ahead, counted: counted, date: now, before: arrival},
		{name: "typed on a device with its clock ahead", answers: []error{failed(400, 0)}, dated: ahead, date: now, before: now.Add(-time.Minute)},
		{name: "an answer without a date", kept: ahead, answers: []error{failed(400, 0)}, dated: arrival, counted: counted, before: now.Add(-time.Minute)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			o, kv, c := newOutbox()
			ctx := context.Background()
			if !tc.kept.IsZero() {
				_ = PutJSON(ctx, kv, untimedKey(linkTo("s1")), tc.kept)
			}

			_ = o.Print(ctx, linkTo("s1"), 480, now, spoolbook.Print{Print: id, Grams: 20}, now)
			send := &fakeSender{answers: tc.answers, dated: spoolbook.Stamp(tc.dated), counted: tc.counted, date: tc.date}
			wait, _ := o.Flush(ctx, send)
			c.advance(wait)
			_, _ = o.Flush(ctx, send)
			if left, _ := o.Pending(ctx); len(left) != 0 {
				t.Fatalf("pending %+v", left)
			}

			c.advance(time.Hour)
			send = &fakeSender{}
			after := now.Add(time.Minute)
			_ = o.Remaining(ctx, linkTo("s1"), 470, now.Add(-time.Minute), 0)
			_, _ = o.Flush(ctx, send)
			_ = o.Remaining(ctx, linkTo("s1"), 460, after, 0)
			_, _ = o.Flush(ctx, send)
			wantSent(t, send, "s1 470 "+spoolbook.Stamp(tc.before), "s1 460 "+spoolbook.Stamp(after))
		})
	}
}

// markKV refuses the reads of a spool's kept time that refuse picks, by their
// number from 1, and every read while down.
type markKV struct {
	KV
	refuse func(read int) bool
	reads  int
	down   bool
}

func (k *markKV) Get(ctx context.Context, key string) ([]byte, error) {
	if strings.HasPrefix(key, untimedPrefix) {
		if k.reads++; k.refuse(k.reads) {
			return nil, errors.New("busy")
		}
	}

	if k.down {
		return nil, errors.New("busy")
	}

	return k.KV.Get(ctx, key)
}

// The store doesn't give the time kept for the spool. Nothing goes, with a time
// or without, until it does: the amount would go as of before that time.
func TestAmountWaitsForTheTimeKept(t *testing.T) {
	t.Parallel()

	for _, timed := range []bool{true, false} {
		// the whole store down with it, so the failure isn't kept either
		for _, down := range []bool{false, true} {
			t.Run(fmt.Sprintf("timed %v, down %v", timed, down), func(t *testing.T) {
				t.Parallel()

				_, mem, c := newOutbox()
				ctx := context.Background()
				kv := &markKV{KV: mem}
				kv.refuse = func(n int) bool { kv.down = down && n == 1; return n == 1 }
				o := NewOutbox(kv, quiet, c.now)
				mark, s1 := c.now(), linkTo("s1")
				_ = PutJSON(ctx, mem, untimedKey(s1), mark)
				_ = o.Remaining(ctx, s1, 470, mark.Add(-30*time.Minute), 0)
				want := "s1 470 " + spoolbook.Stamp(mark)
				if !timed {
					left, _ := o.Pending(ctx)
					left[0].Body.At = ""
					_ = PutJSON(ctx, mem, left[0].Key, left[0])
					want = "s1 470 "
				}

				send := &fakeSender{date: mark}
				wait, err := o.Flush(ctx, send)
				if err != nil || wait != Backoff(1) || len(send.sent) != 0 {
					t.Fatalf("again in %v, %v, sent %v", wait, err, sentAt(send))
				}

				kv.down = false
				c.advance(wait)
				_, _ = o.Flush(ctx, send)
				wantSent(t, send, want)
				if left, _ := o.Pending(ctx); len(left) != 0 {
					t.Errorf("pending %+v", left)
				}
			})
		}
	}
}

// An amount went without a time, and the store stops giving the one kept
// before. The answer's is older, and doesn't replace it.
func TestTimeKeptIsReadBeforeTheSend(t *testing.T) {
	t.Parallel()

	_, mem, c := newOutbox()
	ctx := context.Background()
	kv := &markKV{KV: mem, refuse: func(n int) bool { return n > 1 }}
	o := NewOutbox(kv, quiet, c.now)
	mark, s1 := c.now(), linkTo("s1")
	_ = PutJSON(ctx, mem, untimedKey(s1), mark)
	_ = o.Remaining(ctx, s1, 470, mark, 0)

	send := &fakeSender{answers: []error{failed(400, 0)}, date: mark, dated: spoolbook.Stamp(mark.Add(-time.Hour))}
	_, _ = o.Flush(ctx, send)
	wantSent(t, send, "s1 470 "+spoolbook.Stamp(mark), "s1 470 ")

	var kept time.Time
	if err := GetJSON(ctx, mem, untimedKey(s1), &kept); err != nil || !kept.Equal(mark) {
		t.Errorf("kept %v, %v", kept, err)
	}
}

// A kept time that doesn't parse never will: the amount goes with its own, and
// the record is removed.
func TestUnreadableTimeKeptIsNone(t *testing.T) {
	t.Parallel()

	o, kv, c := newOutbox()
	ctx := context.Background()
	at, s1 := c.now().Add(-time.Hour), linkTo("s1")
	_ = kv.Put(ctx, untimedKey(s1), []byte(`"yesterday"`))
	_ = o.Remaining(ctx, s1, 470, at, 0)

	send := &fakeSender{}
	wait, err := o.Flush(ctx, send)
	if wait != 0 || err != nil {
		t.Errorf("again in %v, %v", wait, err)
	}

	wantSent(t, send, "s1 470 "+spoolbook.Stamp(at))
	if _, err := kv.Get(ctx, untimedKey(s1)); !errors.Is(err, ErrNotFound) {
		t.Errorf("the record is still there: %v", err)
	}
}

// An amount without a time that the spool has already: spoolbook sets nothing
// and answers with the time from before the print that left it so. What is
// kept from that print stands.
func TestUntimedAmountTheSpoolHadKeepsTheLaterTime(t *testing.T) {
	t.Parallel()

	o, kv, c := newOutbox()
	ctx := context.Background()
	arrived := c.now()
	_ = PutJSON(ctx, kv, untimedKey(linkTo("s1")), arrived)
	r := 480.0
	_ = PutJSON(ctx, kv, remainingKey(linkTo("s1")), Entry{
		Key: remainingKey(linkTo("s1")), Spool: linkTo("s1"), Body: spoolbook.Update{Remaining: &r},
	})
	ended := c.now().Add(-30 * time.Minute)
	// queued behind it, not in its place
	send := &fakeSender{unchanged: true, date: c.now(), dated: spoolbook.Stamp(ended.Add(-time.Hour)), during: func() {
		_ = o.Remaining(ctx, linkTo("s1"), 470, ended, 0)
	}}
	_, _ = o.Flush(ctx, send)
	_, _ = o.Flush(ctx, send)
	wantSent(t, send, "s1 480 ", "s1 470 "+spoolbook.Stamp(arrived))
}

// A clock ahead of spoolbook's: the time goes, not the update.
func TestRefusedTimeIsLeftOut(t *testing.T) {
	t.Parallel()

	o, _, c := newOutbox()
	ctx := context.Background()
	p := spoolbook.Print{Print: PrintID("p", "j", time.Time{}, "0"), Grams: 10}
	_ = o.Print(ctx, linkTo("s1"), 500, c.now(), p, c.now())
	_ = o.Remaining(ctx, linkTo("s1"), 490, c.now(), 0)

	// refused, then the network fails: kept, without the time from then on
	dated := spoolbook.Stamp(c.now().Add(time.Hour))
	send := &fakeSender{answers: []error{failed(400, 0), networkDown}, dated: dated, date: c.now().Add(time.Hour)}
	wait, _ := o.Flush(ctx, send)
	if left, _ := o.Pending(ctx); len(left) != 2 || left[0].Body.At != "" || left[0].Body.Print == nil || left[0].Attempts != 1 {
		t.Fatalf("pending %+v", left)
	}

	c.advance(wait)
	_, _ = o.Flush(ctx, send)
	wantSent(t, send, "s1 500 2026-11-19T10:00:00.000Z print 2026-11-19T10:00:00.000Z", "s1 500  print ", "s1 500  print ",
		"s1 490 "+dated)

	if left, _ := o.Pending(ctx); len(left) != 0 {
		t.Fatalf("pending %+v", left)
	}
}

// Refused for something else: tried once without the time, dropped, and the
// next one keeps its own.
func TestRefusedWithoutItsTimeTooIsDropped(t *testing.T) {
	t.Parallel()

	o, _, c := newOutbox()
	ctx := context.Background()
	p := spoolbook.Print{Print: PrintID("p", "j", time.Time{}, "0"), Grams: 10}
	_ = o.Print(ctx, linkTo("s1"), 500, c.now(), p, c.now())
	_ = o.Remaining(ctx, linkTo("s1"), 490, c.now(), 0)

	send := &fakeSender{answers: []error{failed(400, 0), failed(400, 0)}}
	_, _ = o.Flush(ctx, send)
	wantSent(t, send, "s1 500 2026-11-19T10:00:00.000Z print 2026-11-19T10:00:00.000Z", "s1 500  print ", "s1 490 2026-11-19T10:00:00.000Z")

	if left, _ := o.Pending(ctx); len(left) != 0 {
		t.Fatalf("pending %+v", left)
	}
}

// Spoolbook keeps an amount set since, and answers 200 with changed false:
// that is an answer, not a failure to try again.
func TestUnchangedUpdateIsNotSentAgain(t *testing.T) {
	t.Parallel()

	o, _, c := newOutbox()
	ctx := context.Background()
	_ = o.Remaining(ctx, linkTo("s1"), 500, c.now(), 0)

	send := &fakeSender{unchanged: true}
	_, _ = o.Flush(ctx, send)
	c.advance(BackoffMax)
	_, _ = o.Flush(ctx, send)
	wantSent(t, send, "s1 500 2026-11-19T10:00:00.000Z")
}
