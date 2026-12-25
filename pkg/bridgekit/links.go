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

// Link maps one outside spool, the one the bridge listens to, to one
// spoolbook spool.
type Link struct {
	// OutsideSpool is the bridge's own id for the spool (a Materials spool
	// id, a Spoolman spool id).
	OutsideSpool int64 `json:"outside_spool"`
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
	// outside names the bridge's spool in what people read, as "Materials
	// spool" or "Spoolman spool".
	outside string
	mu      sync.Mutex
}

// NewLinks returns the links in kv. outside is what the bridge calls its own
// spool, for the errors people see.
func NewLinks(kv KV, outside string) *Links { return &Links{kv: kv, outside: outside} }

// Get returns the link of an outside spool, and ErrNotFound for none, which is
// ErrUnreadable too where one is there and doesn't parse.
func (l *Links) Get(ctx context.Context, id int64) (Link, error) {
	var link Link
	err := GetJSON(ctx, l.kv, linkKey(id), &link)
	// a link without a usable spool (an older release's rewrite of a converted
	// link) is no link: it is replaced when the spool is linked again. So is
	// one that doesn't parse, which would else fail every event of the spool
	// and hold up the other spools of its prints. List still reports that one.
	if errors.Is(err, ErrUnreadable) {
		return Link{}, fmt.Errorf("%w: %w", ErrNotFound, err)
	}

	if err == nil && (link.OutsideSpool <= 0 || link.Spool.Validate() != nil) {
		return Link{}, ErrNotFound
	}

	return link, err
}

// Put adds or replaces a link. Its Remaining is what the spoolbook spool has
// already; nil sends the next weight, whatever was queued for the link before.
func (l *Links) Put(ctx context.Context, link Link) error {
	if link.OutsideSpool <= 0 {
		return fmt.Errorf("a link needs a %s id above 0", l.outside)
	}

	if err := link.Spool.Validate(); err != nil {
		return err
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	return PutJSON(ctx, l.kv, linkKey(link.OutsideSpool), link)
}

// Move points a link at where its spoolbook spool is now, and keeps what was
// last queued: it is the same spool. It writes nothing if the link was removed
// or no longer names from.
func (l *Links) Move(ctx context.Context, id int64, from, to spoolbook.Spool) error {
	if err := to.Validate(); err != nil {
		return err
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	link, err := l.Get(ctx, id)
	if errors.Is(err, ErrNotFound) || (err == nil && link.Spool != from) {
		return nil
	}

	if err != nil {
		return err
	}

	link.Spool = to

	return PutJSON(ctx, l.kv, linkKey(id), link)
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

// List returns every link, by outside spool id.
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
		if link.OutsideSpool <= 0 || link.Spool.Validate() != nil {
			continue
		}

		links = append(links, link)
	}

	return links, nil
}

// ParseID reads an outside spool id from a path or form.
func (l *Links) ParseID(s string) (int64, error) {
	id, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("%q is not a %s id", s, l.outside)
	}

	return id, nil
}
