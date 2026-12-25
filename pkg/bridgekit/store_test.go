package bridgekit

import (
	"context"
	"testing"
)

func TestBelongsClearsAnotherLibrarysRecords(t *testing.T) {
	ctx := context.Background()
	kv := NewMemKV()

	_ = kv.Put(ctx, "link/1", []byte("x"))
	_ = kv.Put(ctx, "outbox/r/1", []byte("x"))
	_ = kv.Put(ctx, "untimed/1", []byte("x"))
	_ = kv.Put(ctx, "twins/state", []byte("x"))
	_ = kv.Put(ctx, "on/1", []byte("x"))

	// nothing noted: what is kept is this library's
	if err := Belongs(ctx, kv, "lib_a", "twins/"); err != nil {
		t.Fatal(err)
	}

	if _, err := kv.Get(ctx, "link/1"); err != nil {
		t.Fatal("the first library's link went")
	}

	if err := Belongs(ctx, kv, "lib_b", "twins/"); err != nil {
		t.Fatal(err)
	}

	for _, k := range []string{"link/1", "outbox/r/1", "untimed/1", "twins/state"} {
		if _, err := kv.Get(ctx, k); err == nil {
			t.Fatalf("%s kept for another library", k)
		}
	}

	if _, err := kv.Get(ctx, "on/1"); err != nil {
		t.Fatal("a record outside the prefixes went")
	}
}
