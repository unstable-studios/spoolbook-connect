package connect

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

// LibraryReader reads the spoolbook library this module sends to.
type LibraryReader interface {
	Library(ctx context.Context, since int) (spoolbook.Library, error)
}

// LibraryFresh is how long a library read answers GET /library before it is
// read again.
const LibraryFresh = time.Minute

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
}

// libraryCache holds the last library read.
type libraryCache struct {
	mu     sync.Mutex
	reader LibraryReader
	lib    *spoolbook.Library
	read   time.Time
	name   *LibraryName
}

// SetLibrary sets where the library is read from, once the settings are
// taken. Until then GET /library says what to set up.
func (rt *Routes) SetLibrary(r LibraryReader) {
	rt.lib.mu.Lock()
	defer rt.lib.mu.Unlock()

	rt.lib.reader, rt.lib.lib = r, nil
}

// SetLibraryName sets the library spoolbook named for the token, shown in the
// status.
func (rt *Routes) SetLibraryName(self spoolbook.Self) {
	rt.lib.mu.Lock()
	defer rt.lib.mu.Unlock()

	rt.lib.name = &LibraryName{ID: self.Library.ID, Name: self.Library.Name}
}

func (rt *Routes) libraryName() *LibraryName {
	rt.lib.mu.Lock()
	defer rt.lib.mu.Unlock()

	return rt.lib.name
}

// readLibrary answers the library, read again once LibraryFresh is up. A
// read that fails answers the error; the last library is kept for the moves.
func (rt *Routes) readLibrary(ctx context.Context) (*spoolbook.Library, error) {
	rt.lib.mu.Lock()
	defer rt.lib.mu.Unlock()

	if rt.lib.reader == nil {
		return nil, errNotSetUp
	}

	if rt.lib.lib != nil && rt.now().Sub(rt.lib.read) < LibraryFresh {
		return rt.lib.lib, nil
	}

	since := 0
	if rt.lib.lib != nil {
		since = rt.lib.lib.Revision
	}

	got, err := rt.lib.reader.Library(ctx, since)
	if err != nil {
		return nil, err
	}

	if !got.Unchanged || rt.lib.lib == nil {
		rt.lib.lib = &got
	}

	rt.lib.read = rt.now()

	return rt.lib.lib, nil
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

	if why := rt.Setup(); why != "" {
		refuse(w, http.StatusConflict, "not-set-up", why)
		return
	}

	lib, err := rt.readLibrary(r.Context())
	switch {
	case err == errNotSetUp:
		refuse(w, http.StatusConflict, "not-set-up", "Enter a library token and the library ID in Settings.")
	case err != nil:
		refuse(w, http.StatusBadGateway, "spoolbook", "Can't read the library from spoolbook. Try again in a minute.")
	default:
		answer(w, http.StatusOK, LibraryAnswer{Revision: lib.Revision, Rows: LibraryRows(*lib)})
	}
}
