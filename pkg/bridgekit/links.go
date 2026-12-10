package bridgekit

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

// Link maps one Materials spool to one spoolbook spool.
type Link struct {
	// MaterialsSpool is the Materials spool id.
	MaterialsSpool int64 `json:"materials_spool"`
	spoolbook.Spool
	// Remaining is the last amount left queued for spoolbook, nil before the
	// first.
	Remaining *float64 `json:"remaining,omitempty"`
}

const linkPrefix = "link/"

func linkKey(id int64) string { return linkPrefix + strconv.FormatInt(id, 10) }

// Links keeps links in the store, one record each. The lock keeps a
// read-then-write (Noted) from undoing a Put or Delete made meanwhile.
type Links struct {
	kv KV
	mu sync.Mutex
}

// NewLinks returns the links in kv.
func NewLinks(kv KV) *Links { return &Links{kv: kv} }

// Get returns the link of a Materials spool, and ErrNotFound for none.
func (l *Links) Get(ctx context.Context, id int64) (Link, error) {
	var link Link
	err := GetJSON(ctx, l.kv, linkKey(id), &link)
	// a link without a usable spool (an older release's rewrite of a converted
	// link) is no link: it is replaced when the spool is linked again
	if err == nil && link.Spool.Validate() != nil {
		return Link{}, ErrNotFound
	}

	return link, err
}

// Put adds or replaces a link. Replacing one forgets what was last queued, so
// the next weight is sent.
func (l *Links) Put(ctx context.Context, link Link) error {
	if link.MaterialsSpool <= 0 {
		return errors.New("materials_spool must be a Materials spool id")
	}

	if err := link.Spool.Validate(); err != nil {
		return err
	}

	link.Remaining = nil

	l.mu.Lock()
	defer l.mu.Unlock()

	return PutJSON(ctx, l.kv, linkKey(link.MaterialsSpool), link)
}

// Noted records what was last queued for a link. It reads the link again, and
// writes nothing if it was removed or now names another spoolbook spool.
func (l *Links) Noted(ctx context.Context, id int64, target spoolbook.Spool, remaining float64) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	link, err := l.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return nil
	}

	if err != nil {
		return err
	}

	if link.Spool != target {
		return nil
	}

	link.Remaining = &remaining

	return PutJSON(ctx, l.kv, linkKey(id), link)
}

// Delete removes a link, and ErrNotFound for none.
func (l *Links) Delete(ctx context.Context, id int64) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.kv.Delete(ctx, linkKey(id))
}

// List returns every link, by Materials spool id.
func (l *Links) List(ctx context.Context) ([]Link, error) {
	keys, err := l.kv.List(ctx, linkPrefix)
	if err != nil {
		return nil, err
	}

	links := make([]Link, 0, len(keys))
	for _, key := range keys {
		var link Link
		if err := GetJSON(ctx, l.kv, key, &link); err != nil {
			if errors.Is(err, ErrNotFound) {
				continue
			}

			return nil, fmt.Errorf("read %s: %w", key, err)
		}

		// see Get
		if link.Spool.Validate() != nil {
			continue
		}

		links = append(links, link)
	}

	return links, nil
}

// ParseSpoolID reads a Materials spool id from a path or form.
func ParseSpoolID(s string) (int64, error) {
	id, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("%q is not a Materials spool id", s)
	}

	return id, nil
}
