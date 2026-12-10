package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/unstable-studios/spoolbook-connect/pkg/bridgekit"
)

// linksKV fails every read of the links until it is let through.
type linksKV struct {
	bridgekit.KV
	broken atomic.Bool
}

func (k *linksKV) List(ctx context.Context, prefix string) ([]string, error) {
	if k.broken.Load() && prefix == "link/" {
		return nil, errors.New("store down")
	}

	return k.KV.List(ctx, prefix)
}

// Nothing that reads the links or the queue starts before they are converted,
// and the status says why while they aren't.
func TestBeginStartsAfterTheConversion(t *testing.T) {
	t.Parallel()

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	kv := &linksKV{KV: bridgekit.NewMemKV()}
	kv.broken.Store(true)

	var why atomic.Value

	why.Store("")

	started := make(chan struct{})
	go begin(context.Background(), kv, log, bridgekit.NewLinks(kv, "Materials spool"), bridgekit.NewOutbox(kv, log, time.Now),
		func(s string) { why.Store(s) }, func() { close(started) })

	select {
	case <-started:
		t.Fatal("started before the conversion worked")
	case <-time.After(400 * time.Millisecond):
	}

	if got := why.Load().(string); !strings.HasPrefix(got, "Can't convert the stored links and queue. Trying again. ") {
		t.Errorf("why = %q", got)
	}

	kv.broken.Store(false)

	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("never started")
	}

	if why.Load().(string) != "" {
		t.Errorf("still says %q", why.Load())
	}
}

func TestBeginStopsWithTheModule(t *testing.T) {
	t.Parallel()

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	kv := &linksKV{KV: bridgekit.NewMemKV()}
	kv.broken.Store(true)

	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		begin(ctx, kv, log, bridgekit.NewLinks(kv, "Materials spool"), bridgekit.NewOutbox(kv, log, time.Now),
			func(string) {}, func() { t.Error("started") })
		close(done)
	}()

	stop()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("did not return")
	}
}

// notReadyKV fails the queue's list, which is what Ready asks, and counts the
// reads of the links, which Migrate makes first.
type notReadyKV struct {
	bridgekit.KV
	notReady  atomic.Bool
	linkReads atomic.Int32
}

func (k *notReadyKV) List(ctx context.Context, prefix string) ([]string, error) {
	if prefix == "link/" {
		k.linkReads.Add(1)
	}

	if k.notReady.Load() && prefix == "outbox/" {
		return nil, errors.New("not ready")
	}

	return k.KV.List(ctx, prefix)
}

// Until the store answers, Migrate isn't tried, so an ordinary start shows no
// failure.
func TestBeginWaitsForTheStore(t *testing.T) {
	t.Parallel()

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	kv := &notReadyKV{KV: bridgekit.NewMemKV()}
	kv.notReady.Store(true)

	var why atomic.Value

	why.Store("")

	started := make(chan struct{})
	go begin(context.Background(), kv, log, bridgekit.NewLinks(kv, "Materials spool"), bridgekit.NewOutbox(kv, log, time.Now),
		func(s string) { why.Store(s) }, func() { close(started) })

	select {
	case <-started:
		t.Fatal("started before the store answered")
	case <-time.After(400 * time.Millisecond):
	}

	if n := kv.linkReads.Load(); n != 0 {
		t.Errorf("Migrate ran %d times before the store answered", n)
	}

	if why.Load().(string) != "" {
		t.Errorf("why = %q", why.Load())
	}

	kv.notReady.Store(false)

	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("never started")
	}
}
