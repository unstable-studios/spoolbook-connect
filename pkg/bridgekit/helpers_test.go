package bridgekit

import (
	"io"
	"log/slog"
	"time"

	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }
func newClock() *clock                   { return &clock{t: time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)} }
func linkTo(spool string) spoolbook.Spool {
	return spoolbook.Spool{Vendor: "prusament", Filament: "pla", Spool: spool}
}
