package connect

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/unstable-studios/spoolbook-connect/internal/setup"
	"github.com/unstable-studios/spoolbook-connect/internal/twins"
	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

// LibraryReader reads the spoolbook library this module sends to.
type LibraryReader interface {
	Library(ctx context.Context, since int) (spoolbook.Library, error)
	// SpoolPage is the address of a spool's page in spoolbook.
	SpoolPage(s spoolbook.Spool) string
}

// LibraryFresh is how long a library read answers GET /library before it is
// read again.
const LibraryFresh = time.Minute

// LibraryRetry is how long after a failed read GET /library answers from what
// it has rather than asking spoolbook again.
const LibraryRetry = 15 * time.Second

// LibraryName is the library spoolbook says the token belongs to.
type LibraryName struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// LibraryRow is one spoolbook spool, as the page's picker lists it.
type LibraryRow struct {
	// Path is "<brand>/<slug>/<spool>", what a link names.
	Path         string   `json:"path"`
	Brand        string   `json:"brand"`
	Filament     string   `json:"filament"`
	Spool        string   `json:"spool"`
	FilamentName string   `json:"filament_name"`
	BrandName    string   `json:"brand_name"`
	Material     string   `json:"material"`
	Color        string   `json:"color,omitempty"`
	Swatch       []string `json:"swatch,omitempty"`
	Remaining    *float64 `json:"remaining,omitempty"`
	NetWeight    *float64 `json:"net_weight,omitempty"`
	Finished     string   `json:"finished,omitempty"`
	Tag          string   `json:"tag,omitempty"`
}

// LibraryAnswer is GET /library.
type LibraryAnswer struct {
	Revision int          `json:"revision"`
	Rows     []LibraryRow `json:"rows"`
	// Stale is set when spoolbook didn't answer the last read, and this is
	// the library as it was read before.
	Stale bool `json:"stale,omitempty"`
}

// libraryCache holds the last library read.
//
// mu guards the fields and is never held across a request to spoolbook, so
// GET /spools and GET /status don't wait on a slow spoolbook. fetching lets
// one read go to spoolbook at a time; the others wait for it and take what
// it read.
type libraryCache struct {
	mu       sync.Mutex
	fetching sync.Mutex
	reader   LibraryReader
	lib      *spoolbook.Library
	read     time.Time
	failed   time.Time
	// gen counts changes this module made to the library: a read that went
	// out before one isn't fresh when it comes back
	gen  int
	err  error
	name *LibraryName
}

// SetLibrary sets where the library is read from, once the settings are
// taken. Until then GET /library says what to set up.
func (rt *Routes) SetLibrary(r LibraryReader) {
	rt.lib.mu.Lock()
	defer rt.lib.mu.Unlock()

	rt.lib.reader, rt.lib.lib, rt.lib.err = r, nil, nil
	rt.lib.read, rt.lib.failed = time.Time{}, time.Time{}
}

// SetLibraryName sets the library spoolbook named for the token, shown in the
// status.
func (rt *Routes) SetLibraryName(self spoolbook.Self) {
	rt.lib.mu.Lock()
	defer rt.lib.mu.Unlock()

	rt.lib.name = &LibraryName{ID: self.Library.ID, Name: self.Library.Name}
}

// ClearLibraryName forgets it, on disconnect.
func (rt *Routes) ClearLibraryName() {
	rt.lib.mu.Lock()
	defer rt.lib.mu.Unlock()

	rt.lib.name = nil
}

func (rt *Routes) libraryName() *LibraryName {
	rt.lib.mu.Lock()
	defer rt.lib.mu.Unlock()

	return rt.lib.name
}

// readLibrary answers the library, read again once LibraryFresh is up. When
// spoolbook doesn't answer, it answers the last library read with stale set,
// and asks spoolbook again only after LibraryRetry; with no library read yet,
// the error.
func (rt *Routes) readLibrary(ctx context.Context) (lib *spoolbook.Library, stale bool, err error) {
	cached := func() (*spoolbook.Library, bool, error, bool) {
		rt.lib.mu.Lock()
		defer rt.lib.mu.Unlock()

		switch {
		case rt.lib.reader == nil:
			return nil, false, errNotSetUp, true
		case rt.lib.lib != nil && rt.now().Sub(rt.lib.read) < LibraryFresh:
			return rt.lib.lib, false, nil, true
		case rt.lib.err != nil && rt.now().Sub(rt.lib.failed) < LibraryRetry:
			if rt.lib.lib != nil {
				return rt.lib.lib, true, nil, true
			}

			return nil, false, rt.lib.err, true
		}

		return nil, false, nil, false
	}

	if lib, stale, err, done := cached(); done {
		return lib, stale, err
	}

	rt.lib.fetching.Lock()
	defer rt.lib.fetching.Unlock()

	// another request may have read it while this one waited
	if lib, stale, err, done := cached(); done {
		return lib, stale, err
	}

	rt.lib.mu.Lock()
	reader, since, gen := rt.lib.reader, 0, rt.lib.gen
	if rt.lib.lib != nil {
		since = rt.lib.lib.Revision
	}
	rt.lib.mu.Unlock()

	got, err := reader.Library(ctx, since)

	rt.lib.mu.Lock()
	defer rt.lib.mu.Unlock()

	if rt.lib.reader != reader {
		// the settings changed while it was out: this read is of another library
		return nil, false, errNotSetUp
	}

	if err != nil {
		rt.lib.err, rt.lib.failed = err, rt.now()
		rt.log().Warn("can't read the library from spoolbook", "error", err)

		// an older read doesn't stand in for a token that may no longer list
		if spoolbook.InsufficientScope(err) {
			rt.lib.lib = nil
		}

		if rt.lib.lib != nil {
			return rt.lib.lib, true, nil
		}

		return nil, false, err
	}

	if !got.Unchanged || rt.lib.lib == nil {
		rt.lib.lib = &got
	}

	rt.lib.err = nil
	// a change while it was out isn't in this answer: the next read asks again
	if rt.lib.gen == gen {
		rt.lib.read = rt.now()
	}

	return rt.lib.lib, false, nil
}

// libraryChanged makes the next library read ask spoolbook, as after this
// module added a spool to it, and a read already out doesn't count as fresh.
func (rt *Routes) libraryChanged() {
	rt.lib.mu.Lock()
	defer rt.lib.mu.Unlock()

	rt.lib.read = time.Time{}
	rt.lib.gen++
}

// movesNow maps a retired spool path to where it is, from the last library
// read; empty before one.
func (rt *Routes) movesNow() map[string]string {
	rt.lib.mu.Lock()
	defer rt.lib.mu.Unlock()

	out := map[string]string{}
	if rt.lib.lib == nil {
		return out
	}

	for _, m := range rt.lib.lib.Moved {
		out[m.From] = m.To
	}

	return out
}

type notSetUp struct{}

func (notSetUp) Error() string { return "not set up" }

var errNotSetUp error = notSetUp{}

// LibraryRows flattens a library to one row per spool, ordered by path.
func LibraryRows(lib spoolbook.Library) []LibraryRow {
	rows := []LibraryRow{}

	for _, f := range lib.Filaments {
		brand, slug, ok := cutFilament(f.ID)
		if !ok {
			continue
		}

		colors := map[string]spoolbook.LibraryColor{}
		for _, c := range f.Colors {
			colors[c.ID] = c
		}

		for _, s := range f.Spools {
			row := LibraryRow{
				Path: f.ID + "/" + s.ID, Brand: brand, Filament: slug, Spool: s.ID,
				FilamentName: f.Name, BrandName: f.Brand, Material: f.Material,
				Remaining: s.Remaining, NetWeight: s.NetWeight, Finished: s.Finished, Tag: s.Tag,
			}

			if c, ok := colors[s.Color]; ok {
				row.Color, row.Swatch = c.Name, c.Swatch
			}

			rows = append(rows, row)
		}
	}

	sort.Slice(rows, func(i, j int) bool { return rows[i].Path < rows[j].Path })

	return rows
}

// cutFilament splits a filament id, "<brand>/<slug>".
func cutFilament(id string) (string, string, bool) {
	brand, slug, ok := strings.Cut(id, "/")

	return brand, slug, ok && brand != "" && slug != ""
}

func (rt *Routes) library(w http.ResponseWriter, r *http.Request) {
	noStore(w)

	if rt.refuseSetup(w) {
		return
	}

	lib, stale, err := rt.readLibrary(r.Context())
	switch {
	case err == errNotSetUp:
		refuse(w, http.StatusConflict, "not-set-up", "Enter a library token and the library ID in Settings.")
	case spoolbook.InsufficientScope(err):
		refuseScope(w)
	case err != nil:
		refuse(w, http.StatusBadGateway, "spoolbook", "Can't read the library from Spoolbook. Try again in a minute.")
	default:
		answer(w, http.StatusOK, LibraryAnswer{Revision: lib.Revision, Rows: LibraryRows(*lib), Stale: stale})

		// the page opening is a reason to make twins now, not in 5 minutes
		if rt.Opened != nil && !stale {
			rt.Opened()
		}
	}
}

// refuseSetup refuses while the settings need fixing, and says whether it
// did. Spoolbook being down while the token is checked isn't a setting to
// fix: the read that follows says it's down.
func (rt *Routes) refuseSetup(w http.ResponseWriter) bool {
	switch why := rt.Setup(); why {
	case "", setup.Unreachable:
		return false
	case setup.TokenScope:
		refuseScope(w)
	default:
		refuse(w, http.StatusConflict, "not-set-up", why)
	}

	return true
}

// refuseScope says the token's scope doesn't allow listing and adding.
func refuseScope(w http.ResponseWriter) {
	refuse(w, http.StatusConflict, twins.CodeTokenScope, setup.TokenScope)
}

// Library reads the library through the same cache as the Spools page.
// Stale is set when spoolbook couldn't answer and an older read stands in.
func (rt *Routes) Library(ctx context.Context) (*spoolbook.Library, bool, error) {
	return rt.readLibrary(ctx)
}
