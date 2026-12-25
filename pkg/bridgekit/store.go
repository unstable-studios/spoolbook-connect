// Package bridgekit is what a spoolbook bridge shares whatever it listens to:
// the key/value store it keeps state in, the links from the outside spool ids
// to spoolbook spools, the outbox that holds updates until spoolbook takes
// them, and the fixed print ids that stop a retry counting a print twice. It
// imports no SDK; an adapter (Prusa Connect, Spoolman) wires it to its source.
package bridgekit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
)

// ErrNotFound is a key with no record.
var ErrNotFound = errors.New("bridgekit: no record")

// ErrUnreadable is a record that is there and doesn't parse. Any other error
// but ErrNotFound is the store not answering, which says nothing of the
// record: Connect refuses a call while too many run.
var ErrUnreadable = errors.New("bridgekit: unreadable record")

// KV is the module's key/value store (stateapi.Records in Connect).
type KV interface {
	Get(ctx context.Context, key string) ([]byte, error)
	Put(ctx context.Context, key string, value []byte) error
	Delete(ctx context.Context, key string) error
	// List returns the keys under prefix, sorted.
	List(ctx context.Context, prefix string) ([]string, error)
}

// GetJSON reads the record at key into into. It answers ErrNotFound for none
// and ErrUnreadable for one that doesn't parse.
func GetJSON(ctx context.Context, kv KV, key string, into any) error {
	raw, err := kv.Get(ctx, key)
	if err != nil {
		return err
	}

	if err := json.Unmarshal(raw, into); err != nil {
		return fmt.Errorf("%w: %w", ErrUnreadable, err)
	}

	return nil
}

// PutJSON writes v as JSON at key.
func PutJSON(ctx context.Context, kv KV, key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}

	return kv.Put(ctx, key, raw)
}

// MemKV is a KV in memory, for tests.
type MemKV struct {
	mu   sync.Mutex
	data map[string][]byte
}

// NewMemKV returns an empty store.
func NewMemKV() *MemKV { return &MemKV{data: map[string][]byte{}} }

func (m *MemKV) Get(_ context.Context, key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	v, ok := m.data[key]
	if !ok {
		return nil, ErrNotFound
	}

	return slices.Clone(v), nil
}

func (m *MemKV) Put(_ context.Context, key string, value []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.data[key] = slices.Clone(value)

	return nil
}

func (m *MemKV) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.data[key]; !ok {
		return ErrNotFound
	}

	delete(m.data, key)

	return nil
}

func (m *MemKV) List(_ context.Context, prefix string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var keys []string
	for _, k := range slices.Sorted(maps.Keys(m.data)) {
		if strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}

	return keys, nil
}

// libraryKey holds the spoolbook library the records belong to.
const libraryKey = "library"

// Belongs says the records are for library. Records kept for another one
// (its links, the updates waiting for it, and the extra prefixes, such as
// twins) are deleted first; with none noted, what is kept is taken as this
// library's.
func Belongs(ctx context.Context, kv KV, library string, extra ...string) error {
	raw, err := kv.Get(ctx, libraryKey)

	switch {
	case err == nil && string(raw) == library:
		return nil
	case err == nil:
		for _, prefix := range append([]string{linkPrefix, outboxPrefix, untimedPrefix, badPrefix}, extra...) {
			keys, err := kv.List(ctx, prefix)
			if err != nil {
				return err
			}

			for _, k := range keys {
				if err := kv.Delete(ctx, k); err != nil && !errors.Is(err, ErrNotFound) {
					return err
				}
			}
		}

		for _, k := range []string{seqKey, pauseKey} {
			if err := kv.Delete(ctx, k); err != nil && !errors.Is(err, ErrNotFound) {
				return err
			}
		}
	case !errors.Is(err, ErrNotFound):
		return err
	}

	return kv.Put(ctx, libraryKey, []byte(library))
}
