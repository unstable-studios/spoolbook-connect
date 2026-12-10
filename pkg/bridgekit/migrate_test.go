package bridgekit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// stored 0.2.6 records, as that version wrote them
const (
	storedLink  = `{"materials_spool":12,"vendor":"prusament","filament":"pla","spool":"a","remaining":412.5}`
	storedEntry = `{"key":%q,"spool":{"vendor":"prusament","filament":"pla","spool":"a"},` +
		`"body":{"remaining":250},"seq":7,"attempts":2,"not_before":"2026-11-19T10:00:00Z","last_error":"503"}`
)

func seedOld(t *testing.T, kv KV) string {
	t.Helper()

	ctx := context.Background()
	key := remainingKey(linkTo("a"))

	if err := kv.Put(ctx, linkKey(12), []byte(storedLink)); err != nil {
		t.Fatal(err)
	}

	if err := kv.Put(ctx, key, []byte(fmt.Sprintf(storedEntry, key))); err != nil {
		t.Fatal(err)
	}

	return key
}

func TestMigrateStoredRecordsStillLoad(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	kv := NewMemKV()
	key := seedOld(t, kv)

	if err := Migrate(ctx, kv, quiet, NewLinks(kv, "Materials spool"), NewOutbox(kv, quiet, newClock().now)); err != nil {
		t.Fatal(err)
	}

	link, err := NewLinks(kv, "Materials spool").Get(ctx, 12)
	if err != nil {
		t.Fatal(err)
	}

	if link.OutsideSpool != 12 || link.Spool != linkTo("a") || link.Remaining == nil || *link.Remaining != 412.5 {
		t.Errorf("link = %+v", link)
	}

	c := newClock()
	pending, err := NewOutbox(kv, quiet, c.now).Pending(ctx)
	if err != nil || len(pending) != 1 {
		t.Fatalf("Pending = %+v, %v", pending, err)
	}

	e := pending[0]
	if e.Key != key || e.Spool != linkTo("a") || *e.Body.Remaining != 250 || e.Seq != 7 || e.Attempts != 2 ||
		e.LastError != "503" || !e.NotBefore.Equal(time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("entry = %+v", e)
	}

	for _, k := range []string{linkKey(12), key} {
		raw, _ := kv.Get(ctx, k)
		for _, old := range []string{`"vendor"`, `"materials_spool"`} {
			if bytes.Contains(raw, []byte(old)) {
				t.Errorf("%s still has %s: %s", k, old, raw)
			}
		}
	}
}

func TestMigrateTwice(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	kv := NewMemKV()
	key := seedOld(t, kv)

	if err := Migrate(ctx, kv, quiet, NewLinks(kv, "Materials spool"), NewOutbox(kv, quiet, newClock().now)); err != nil {
		t.Fatal(err)
	}

	first := map[string]string{}
	for _, k := range []string{linkKey(12), key} {
		raw, _ := kv.Get(ctx, k)
		first[k] = string(raw)
	}

	if err := Migrate(ctx, kv, quiet, NewLinks(kv, "Materials spool"), NewOutbox(kv, quiet, newClock().now)); err != nil {
		t.Fatal(err)
	}

	for k, want := range first {
		if raw, _ := kv.Get(ctx, k); string(raw) != want {
			t.Errorf("%s changed on the second run:\n%s\n%s", k, want, raw)
		}
	}
}

// failingKV fails the nth Put, as a crash part way through would.
type failingKV struct {
	KV
	puts, failAt int
}

func (f *failingKV) Put(ctx context.Context, key string, value []byte) error {
	f.puts++
	if f.puts == f.failAt {
		return errors.New("crash")
	}

	return f.KV.Put(ctx, key, value)
}

func TestMigrateResumesAfterACrash(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	mem := NewMemKV()
	key := seedOld(t, mem)

	if err := Migrate(ctx, &failingKV{KV: mem, failAt: 2}, quiet, NewLinks(mem, "Materials spool"), NewOutbox(mem, quiet, newClock().now)); err == nil {
		t.Fatal("the failed write went unreported")
	}

	// the link is converted, the queued write is still whole and old
	if raw, _ := mem.Get(ctx, key); !bytes.Contains(raw, []byte(`"vendor"`)) {
		t.Fatalf("the failed record changed: %s", raw)
	}

	if err := Migrate(ctx, mem, quiet, NewLinks(mem, "Materials spool"), NewOutbox(mem, quiet, newClock().now)); err != nil {
		t.Fatal(err)
	}

	pending, err := NewOutbox(mem, quiet, newClock().now).Pending(ctx)
	if err != nil || len(pending) != 1 || pending[0].Spool != linkTo("a") {
		t.Errorf("Pending = %+v, %v", pending, err)
	}
}

// 0.2.6 reading a converted link re-marshals it on the first weight change:
// brand is dropped and vendor is written empty. The same for a queued update
// it retries. Neither can be sent to, so the link is no link and the update is
// moved aside, not warned about for ever.
func TestMigrateAfterARollback(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	kv := NewMemKV()
	key := seedOld(t, kv)

	if err := Migrate(ctx, kv, quiet, NewLinks(kv, "Materials spool"), NewOutbox(kv, quiet, newClock().now)); err != nil {
		t.Fatal(err)
	}

	// what 0.2.6 writes back
	_ = kv.Put(ctx, linkKey(12), []byte(`{"materials_spool":12,"vendor":"","filament":"pla","spool":"a","remaining":300}`))
	late := remainingKey(linkTo("b"))
	_ = kv.Put(ctx, late, []byte(fmt.Sprintf(
		`{"key":%q,"spool":{"vendor":"","filament":"pla","spool":"b"},"body":{"remaining":250},"seq":8,"attempts":1,"not_before":"2026-11-19T10:00:00Z"}`, late)))

	if err := Migrate(ctx, kv, quiet, NewLinks(kv, "Materials spool"), NewOutbox(kv, quiet, newClock().now)); err != nil {
		t.Fatal(err)
	}

	l := NewLinks(kv, "Materials spool")
	if _, err := l.Get(ctx, 12); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get = %v", err)
	}

	if all, _ := l.List(ctx); len(all) != 0 {
		t.Errorf("List = %+v", all)
	}

	// linking the spool again replaces it
	if err := l.Put(ctx, Link{OutsideSpool: 12, Spool: linkTo("a")}); err != nil {
		t.Fatal(err)
	}

	if link, err := l.Get(ctx, 12); err != nil || link.Spool != linkTo("a") {
		t.Errorf("Get after relinking = %+v, %v", link, err)
	}

	o := NewOutbox(kv, quiet, newClock().now)

	pending, _ := o.Pending(ctx)
	if len(pending) != 1 || pending[0].Key != key {
		t.Errorf("Pending = %+v", pending)
	}

	if _, err := kv.Get(ctx, late); !errors.Is(err, ErrNotFound) {
		t.Errorf("the unsendable update stayed in the queue: %v", err)
	}

	if raw, err := kv.Get(ctx, badPrefix+late); err != nil || !bytes.Contains(raw, []byte(`"seq":8`)) {
		t.Errorf("not kept under bad/: %s, %v", raw, err)
	}
}

// hookKV runs a function when a key is read, once.
type hookKV struct {
	KV
	key  string
	hook func()
	once sync.Once
}

func (h *hookKV) Get(ctx context.Context, key string) ([]byte, error) {
	raw, err := h.KV.Get(ctx, key)
	if key == h.key {
		h.once.Do(h.hook)
	}

	return raw, err
}

// A link removed while Migrate converts it stays removed: the writer waits
// for the lock Migrate holds, so Migrate's write can't bring it back.
func TestMigrateDoesNotUndoADelete(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	mem := NewMemKV()
	_ = seedOld(t, mem)

	links := NewLinks(mem, "Materials spool")
	done := make(chan struct{})
	kv := &hookKV{KV: mem, key: linkKey(12)}
	kv.hook = func() {
		go func() {
			defer close(done)

			_ = links.Delete(ctx, 12)
		}()

		// without the lock the delete is done within moments; with it, it
		// waits for the write that follows
		select {
		case <-done:
		case <-time.After(200 * time.Millisecond):
		}
	}

	if err := Migrate(ctx, kv, quiet, links, NewOutbox(kv, quiet, newClock().now)); err != nil {
		t.Fatal(err)
	}

	<-done

	if _, err := mem.Get(ctx, linkKey(12)); !errors.Is(err, ErrNotFound) {
		t.Errorf("the deleted link is back: %v", err)
	}
}

func TestMigrateLeavesOtherRecords(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	kv := NewMemKV()

	_ = kv.Put(ctx, seqKey, []byte("9"))
	_ = kv.Put(ctx, pauseKey, []byte(`{"status":401}`))
	_ = kv.Put(ctx, linkKey(5), []byte(`not json`))

	if err := Migrate(ctx, kv, quiet, NewLinks(kv, "Materials spool"), NewOutbox(kv, quiet, newClock().now)); err != nil {
		t.Fatal(err)
	}

	for k, want := range map[string]string{seqKey: "9", pauseKey: `{"status":401}`, linkKey(5): "not json"} {
		if raw, _ := kv.Get(ctx, k); string(raw) != want {
			t.Errorf("%s = %s", k, raw)
		}
	}
}

// a link can be in any mix: the two renames are independent
func TestMigrateLinkWithOnlyOneOldKey(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	kv := NewMemKV()

	_ = kv.Put(ctx, linkKey(4), []byte(`{"materials_spool":4,"brand":"prusament","filament":"pla","spool":"c"}`))
	_ = kv.Put(ctx, linkKey(5), []byte(`{"outside_spool":5,"vendor":"prusament","filament":"pla","spool":"d"}`))

	if err := Migrate(ctx, kv, quiet, NewLinks(kv, "Materials spool"), NewOutbox(kv, quiet, newClock().now)); err != nil {
		t.Fatal(err)
	}

	l := NewLinks(kv, "Materials spool")
	for id, spool := range map[int64]string{4: "c", 5: "d"} {
		if link, err := l.Get(ctx, id); err != nil || link.OutsideSpool != id || link.Spool != linkTo(spool) {
			t.Errorf("Get(%d) = %+v, %v", id, link, err)
		}
	}
}
