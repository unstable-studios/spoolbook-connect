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
	"maps"
	"slices"
	"strings"
	"sync"
)

// ErrNotFound is a key with no record.
var ErrNotFound = errors.New("bridgekit: no record")

// KV is the module's key/value store (stateapi.Records in Connect).
type KV interface {
	Get(ctx context.Context, key string) ([]byte, error)
	Put(ctx context.Context, key string, value []byte) error
	Delete(ctx context.Context, key string) error
	// List returns the keys under prefix, sorted.
	List(ctx context.Context, prefix string) ([]string, error)
}

// GetJSON reads the record at key into into.
func GetJSON(ctx context.Context, kv KV, key string, into any) error {
	raw, err := kv.Get(ctx, key)
	if err != nil {
		return err
	}

	return json.Unmarshal(raw, into)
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
