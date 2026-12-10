package bridgekit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
)

// ErrOlderFormat is a stored record an older version wrote after Migrate ran
// (a downgrade, then an upgrade): it is left as it is, and the next Migrate
// converts it.
var ErrOlderFormat = errors.New("bridgekit: record is in an older format; restart the module to convert it")

// A rename is one key a released version stored under another name.
type rename struct{ from, to string }

// spoolRenames are the keys of a spoolbook spool that were renamed.
var spoolRenames = []rename{{"vendor", "brand"}}

// Migrate rewrites the records released versions stored (links and queued
// writes) to the current key names. Run it once on start, before anything
// reads them, and again on every start: it changes only a record still in the
// old format, so it is safe to run twice, and a crash part way leaves each
// record whole, either old or new, for the next run. A record that can't be
// read is left for its reader to deal with. It answers the first store error.
func Migrate(ctx context.Context, kv KV, log *slog.Logger, links *Links, outbox *Outbox) error {
	var first error

	for _, prefix := range []string{linkPrefix, outboxPrefix} {
		keys, err := kv.List(ctx, prefix)
		if err != nil {
			return fmt.Errorf("list %s: %w", prefix, err)
		}

		for _, key := range keys {
			// each record is read and written under the lock its writers take,
			// so a link removed or replaced meanwhile isn't undone
			mu := &links.mu
			if prefix == outboxPrefix {
				mu = &outbox.mu
			}

			mu.Lock()
			n, err := migrateRecord(ctx, kv, key)
			mu.Unlock()
			if err != nil {
				log.Warn("could not convert a stored record", "key", key, "error", err)

				if first == nil {
					first = fmt.Errorf("convert %s: %w", key, err)
				}

				continue
			}

			if n > 0 {
				log.Info("converted a stored record", "key", key)
			}
		}
	}

	return first
}

// migrateRecord renames the old keys in one record, and says how many it
// renamed. It writes only when it renamed something.
func migrateRecord(ctx context.Context, kv KV, key string) (int, error) {
	raw, err := kv.Get(ctx, key)
	if errors.Is(err, ErrNotFound) {
		return 0, nil
	}

	if err != nil {
		return 0, err
	}

	var rec map[string]json.RawMessage
	if json.Unmarshal(raw, &rec) != nil {
		return 0, nil
	}

	n := 0

	switch {
	case strings.HasPrefix(key, linkPrefix):
		// the spool's keys sit beside the link's own
		n += renameKeys(rec, spoolRenames)
	case strings.HasPrefix(key, outboxPrefix):
		if nested, ok := rec["spool"]; ok {
			var spool map[string]json.RawMessage
			if json.Unmarshal(nested, &spool) != nil {
				return 0, nil
			}

			if k := renameKeys(spool, spoolRenames); k > 0 {
				out, err := json.Marshal(spool)
				if err != nil {
					return 0, err
				}

				rec["spool"] = out
				n += k
			}
		}
	}

	if n == 0 {
		return 0, nil
	}

	out, err := json.Marshal(rec)
	if err != nil {
		return 0, err
	}

	return n, kv.Put(ctx, key, out)
}

// renameKeys moves each old key to its new name. When both are there the new
// one wins.
func renameKeys(rec map[string]json.RawMessage, renames []rename) int {
	n := 0

	for _, r := range renames {
		v, ok := rec[r.from]
		if !ok {
			continue
		}

		if _, has := rec[r.to]; !has {
			rec[r.to] = v
		}

		delete(rec, r.from)
		n++
	}

	return n
}
