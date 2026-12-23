package connect

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/prusa3d/prusa-connect/sdk/routesapi"

	"github.com/unstable-studios/spoolbook-connect/internal/bridge"
	"github.com/unstable-studios/spoolbook-connect/internal/pairing"
	"github.com/unstable-studios/spoolbook-connect/internal/setup"
	"github.com/unstable-studios/spoolbook-connect/internal/twins"
	"github.com/unstable-studios/spoolbook-connect/pkg/bridgekit"
	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

// SpoolLister lists Materials' spools for the person asking.
type SpoolLister interface {
	Spools(ctx context.Context, principal string) ([]bridge.MaterialsSpool, error)
}

// Routes is this module's HTTP surface, mounted by the host under
// /api/v1/modules/<namespace>/.
type Routes struct {
	Links  *bridgekit.Links
	Outbox *bridgekit.Outbox
	Jobs   func(ctx context.Context) ([]bridge.Job, error)
	// Relinked runs after a link changed, with the link before (nil for
	// none), to move what spoolbook marks on a printer. Optional.
	Relinked func(ctx context.Context, materialsSpool int64, before *bridgekit.Link) error
	// Log is where a failed Relinked and a failed library read go; slog's
	// default when nil.
	Log    *slog.Logger
	Spools SpoolLister
	// Tools reads a printer's tools for its section; GET
	// /printers/{device_id}/tools answers 503 without it.
	Tools ToolLister
	// Pairing pairs with a library; the pairing routes answer 503 without it.
	Pairing *pairing.Manager
	// Twins plans and makes twins; the plan routes answer 503 without it.
	Twins *twins.Runner
	// Background is the process's context, for an Apply that outlives its
	// request.
	Background context.Context
	// Opened runs when the Spools page read the library: a nudge to make
	// twins now. Optional; it must not block.
	Opened func()
	// KV keeps the key the page's form tokens are made with.
	KV bridgekit.KV

	// Now is the clock for the form keys; time.Now when nil.
	Now func() time.Time

	host atomic.Pointer[string]
	// converting is why the stored records aren't converted yet, empty for
	// none.
	converting atomic.Pointer[string]
	// setup is what to fix in Settings before anything is sent, empty for
	// none.
	setup atomic.Pointer[string]

	keyMu sync.Mutex
	held  *formKeys

	lib libraryCache
}

// SetConverting sets what keeps the stored records from being converted,
// empty once they are. The status shows it.
func (rt *Routes) SetConverting(why string) { rt.converting.Store(&why) }

func (rt *Routes) convertingNow() string {
	if p := rt.converting.Load(); p != nil {
		return *p
	}

	return ""
}

// SetSetup sets what to fix in Settings before anything is sent, empty once
// spoolbook takes the settings. The page and the status show it.
func (rt *Routes) SetSetup(why string) { rt.setup.Store(&why) }

// Setup is what to fix in Settings, empty for nothing.
func (rt *Routes) Setup() string {
	if p := rt.setup.Load(); p != nil {
		return *p
	}

	return ""
}

// SetHost sets spoolbook's host, shown on the page and in the status.
func (rt *Routes) SetHost(host string) { rt.host.Store(&host) }

// Host is spoolbook's host, empty before the settings arrive.
func (rt *Routes) Host() string {
	if h := rt.host.Load(); h != nil {
		return *h
	}

	return ""
}

const formKeysKey = "form-keys"

// The form key is replaced every KeyLife, and the one before it still
// answers for KeyGrace after.
const (
	KeyLife  = 30 * 24 * time.Hour
	KeyGrace = 24 * time.Hour
)

// formKey is one generation of the key the page's tokens are made with.
type formKey struct {
	Epoch int       `json:"epoch"`
	Key   []byte    `json:"key"`
	Made  time.Time `json:"made"`
}

// formKeys are the current key and the one before it.
type formKeys struct {
	Current  formKey  `json:"current"`
	Previous *formKey `json:"previous,omitempty"`
}

func (rt *Routes) now() time.Time {
	if rt.Now != nil {
		return rt.Now()
	}

	return time.Now()
}

// keys reads the keys, made on first use and replaced once KeyLife is up.
func (rt *Routes) keys(ctx context.Context) (formKeys, error) {
	rt.keyMu.Lock()
	defer rt.keyMu.Unlock()

	if rt.held == nil {
		var held formKeys
		err := bridgekit.GetJSON(ctx, rt.KV, formKeysKey, &held)
		switch {
		case errors.Is(err, bridgekit.ErrNotFound):
		case err != nil:
			return formKeys{}, err
		default:
			rt.held = &held
		}
	}

	if rt.held != nil && rt.now().Sub(rt.held.Current.Made) < KeyLife {
		return *rt.held, nil
	}

	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return formKeys{}, err
	}

	next := formKeys{Current: formKey{Epoch: 1, Key: key, Made: rt.now()}}
	if rt.held != nil {
		prev := rt.held.Current
		next.Current.Epoch = prev.Epoch + 1
		next.Previous = &prev
	}

	raw, err := json.Marshal(next)
	if err == nil {
		err = rt.KV.Put(ctx, formKeysKey, raw)
	}

	if err != nil {
		return formKeys{}, err
	}

	rt.held = &next

	return next, nil
}

func sign(k formKey, principal string) string {
	mac := hmac.New(sha256.New, k.Key)
	mac.Write([]byte("page-form\x00" + principal))

	return strconv.Itoa(k.Epoch) + "." + hex.EncodeToString(mac.Sum(nil))
}

// formToken is what the page's forms and the link writes carry: bound to the
// person the host says is asking, so another site can't write for them. The
// host passes a module no cookie, Sec-Fetch-Site or custom header, so it
// can't be bound to those.
func (rt *Routes) formToken(ctx context.Context, principal string) (string, error) {
	keys, err := rt.keys(ctx)
	if err != nil {
		return "", err
	}

	return sign(keys.Current, principal), nil
}

// tokenOK checks a token against the current key, or the previous one within
// KeyGrace of its replacement.
func (rt *Routes) tokenOK(ctx context.Context, principal, token string) (bool, error) {
	keys, err := rt.keys(ctx)
	if err != nil {
		return false, err
	}

	if hmac.Equal([]byte(token), []byte(sign(keys.Current, principal))) {
		return true, nil
	}

	prev := keys.Previous
	if prev == nil || rt.now().Sub(keys.Current.Made) >= KeyGrace {
		return false, nil
	}

	return hmac.Equal([]byte(token), []byte(sign(*prev, principal))), nil
}

// noStore is sent on everything that carries a token or the links.
func noStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
}

// Handler serves the routes.
func (rt *Routes) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /links", rt.listLinks)
	mux.HandleFunc("PUT /links/{materials_spool}", rt.guarded(rt.putLink))
	mux.HandleFunc("DELETE /links/{materials_spool}", rt.guarded(rt.deleteLink))
	mux.HandleFunc("GET /token", rt.token)
	mux.HandleFunc("GET /spools", rt.listSpools)
	mux.HandleFunc("POST /spools/{materials_spool}/create", rt.guarded(rt.createSpool))
	mux.HandleFunc("GET /status", rt.status)
	mux.HandleFunc("GET /library", rt.library)
	mux.HandleFunc("GET /printers/{device_id}/tools", rt.printerTools)
	rt.planRoutes(mux)
	rt.pairingRoutes(mux)

	return mux
}

// problem is an RFC 9457 problem document. Connect's SDK reads a refusal's
// code only when code, status and title are all there.
type problem struct {
	Code   string `json:"code"`
	Status int    `json:"status"`
	Title  string `json:"title"`
}

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func refuse(w http.ResponseWriter, status int, code, title string) {
	noStore(w)
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(problem{Code: "spoolbook-connect/" + code, Status: status, Title: title})
}

// guarded holds a write to what another site can't send: a JSON body (a form
// can't send one without a preflight) and the caller's token in the token
// query parameter. The host passes a module no custom header, so the token
// can't ride in one.
func (rt *Routes) guarded(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		noStore(w)

		principal := routesapi.PrincipalOf(r)
		if principal == "" {
			refuse(w, http.StatusForbidden, "signed-out", "Sign in to Connect.")
			return
		}

		if r.Method != http.MethodDelete {
			ct, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil || ct != "application/json" {
				refuse(w, http.StatusUnsupportedMediaType, "content-type", "Send JSON (Content-Type: application/json).")
				return
			}
		}

		ok, err := rt.tokenOK(r.Context(), principal, r.URL.Query().Get("token"))
		if err != nil {
			refuse(w, http.StatusBadGateway, "store", "Connect couldn't read this module's data. Try again.")
			return
		}

		if !ok {
			refuse(w, http.StatusForbidden, "token", "Send the token from GET /token as ?token=.")
			return
		}

		next(w, r)
	}
}

// token answers the caller's token for the write routes.
func (rt *Routes) token(w http.ResponseWriter, r *http.Request) {
	noStore(w)

	principal := routesapi.PrincipalOf(r)
	if principal == "" {
		refuse(w, http.StatusForbidden, "signed-out", "Sign in to Connect.")
		return
	}

	tok, err := rt.formToken(r.Context(), principal)
	if err != nil {
		refuse(w, http.StatusBadGateway, "store", "Connect couldn't read this module's data. Try again.")
		return
	}

	answer(w, http.StatusOK, map[string]string{"token": tok})
}

func (rt *Routes) listLinks(w http.ResponseWriter, r *http.Request) {
	noStore(w)

	links, err := rt.Links.List(r.Context())
	if err != nil {
		refuse(w, http.StatusBadGateway, "store", "Can't read the links. Try again.")
		return
	}

	answer(w, http.StatusOK, map[string]any{"links": links})
}

func (rt *Routes) putLink(w http.ResponseWriter, r *http.Request) {
	id, err := rt.Links.ParseID(r.PathValue("materials_spool"))
	if err != nil {
		refuse(w, http.StatusBadRequest, "spool", "Give a Materials spool id.")
		return
	}

	var body spoolbook.Spool
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
	if err := json.Unmarshal(raw, &body); err != nil {
		refuse(w, http.StatusBadRequest, "body", "Send brand, filament and spool.")
		return
	}

	// a body from before the rename sends vendor, not brand
	if body.Brand == "" {
		refuse(w, http.StatusBadRequest, "body", "Send brand, filament and spool.")
		return
	}

	// Spoolbook makes these ids, so a bad one isn't fixed by trying again
	if err := body.Validate(); err != nil {
		refuse(w, http.StatusBadRequest, "link", "Its Spoolbook ID has characters this module can't store. Pick another spool.")
		return
	}

	link := bridgekit.Link{OutsideSpool: id, Spool: body}
	before := rt.linkOf(r.Context(), id)
	if err := rt.Links.Put(r.Context(), link); err != nil {
		refuse(w, http.StatusBadGateway, "store", "Connect couldn't save it. Try again.")
		return
	}

	rt.relinked(r.Context(), id, before)

	answer(w, http.StatusOK, link)
}

func (rt *Routes) deleteLink(w http.ResponseWriter, r *http.Request) {
	id, err := rt.Links.ParseID(r.PathValue("materials_spool"))
	if err != nil {
		refuse(w, http.StatusBadRequest, "spool", "Give a Materials spool id.")
		return
	}

	before := rt.linkOf(r.Context(), id)
	switch err := rt.Links.Delete(r.Context(), id); {
	case errors.Is(err, bridgekit.ErrNotFound):
		refuse(w, http.StatusNotFound, "not-linked", "That spool isn't linked.")
	case err != nil:
		refuse(w, http.StatusBadGateway, "store", "Can't remove the link. Try again.")
	default:
		rt.relinked(r.Context(), id, before)
		w.WriteHeader(http.StatusNoContent)
	}
}

// createSpool adds a Materials spool to spoolbook as a sync would, and
// links it.
func (rt *Routes) createSpool(w http.ResponseWriter, r *http.Request) {
	id, err := rt.Links.ParseID(r.PathValue("materials_spool"))
	if err != nil {
		refuse(w, http.StatusBadRequest, "spool", "Give a Materials spool id.")
		return
	}

	if rt.Twins == nil {
		refuse(w, http.StatusServiceUnavailable, "starting", "Starting. Try again in a moment.")
		return
	}

	// a create from an old read could add a spool spoolbook already has
	lib, stale, err := rt.readLibrary(r.Context())

	switch {
	case err == errNotSetUp:
		refuse(w, http.StatusConflict, "not-set-up", "Connect a library first.")
		return
	case spoolbook.InsufficientScope(err):
		refuseScope(w)
		return
	case err != nil || stale:
		refuse(w, http.StatusBadGateway, "spoolbook", "Can't read the library from Spoolbook. Try again in a minute.")
		return
	}

	path, err := rt.Twins.Create(r.Context(), *lib, id)

	var (
		refused  *twins.CreateError
		unlinked *twins.LinkError
	)

	switch {
	case errors.Is(err, twins.ErrLinked):
		refuse(w, http.StatusConflict, "linked", "This spool is linked already.")
		return
	case errors.Is(err, twins.ErrNotFree):
		refuse(w, http.StatusConflict, "not-free", "This spool isn't in stock in Materials.")
		return
	case errors.Is(err, twins.ErrPlanned):
		refuse(w, http.StatusConflict, "planned", "The next sync links this spool to its Spoolbook spool.")
		return
	case errors.Is(err, twins.ErrApplying):
		refuse(w, http.StatusConflict, "running", "The first sync is running. Try again when it finishes.")
		return
	case spoolbook.InsufficientScope(err):
		rt.log().Warn("could not add the spool to spoolbook", "spool", id, "error", err)
		refuseScope(w)
		return
	case errors.Is(err, twins.ErrNoSpoolbook):
		rt.log().Warn("could not add the spool to spoolbook", "spool", id, "error", err)
		refuse(w, http.StatusBadGateway, "spoolbook", "Can't reach Spoolbook. Try again in a minute.")
		return
	case errors.As(err, &refused):
		refuse(w, http.StatusBadGateway, "create", sentence(refused.Reason))
		return
	case errors.As(err, &unlinked):
		rt.log().Warn("spoolbook added the spool but the link wasn't kept", "spool", id, "path", unlinked.Path, "error", err)
		rt.libraryChanged()
		refuse(w, http.StatusBadGateway, "store", "Spoolbook has the new spool, but Connect couldn't link it. Pick it from the list.")
		return
	case err != nil:
		rt.log().Warn("could not add the spool to spoolbook", "spool", id, "error", err)
		refuse(w, http.StatusBadGateway, "store", "Try again.")
		return
	}

	rt.libraryChanged()

	link, err := rt.Links.Get(r.Context(), id)
	if err != nil {
		// it is linked: answer what was made
		parts := strings.SplitN(path, "/", 3)
		for len(parts) < 3 {
			parts = append(parts, "")
		}
		link = bridgekit.Link{OutsideSpool: id, Spool: spoolbook.Spool{Brand: parts[0], Filament: parts[1], Spool: parts[2]}}
	}

	answer(w, http.StatusOK, link)
}

// sentence makes a reason read as one: a capital first and a period last.
func sentence(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "Spoolbook didn't say why. Try again."
	}

	r, n := utf8.DecodeRuneInString(s)
	s = string(unicode.ToUpper(r)) + s[n:]
	if !strings.ContainsAny(s[len(s)-1:], ".!?") {
		s += "."
	}

	return s
}

// linkOf is a Materials spool's link, nil for none or an unreadable one.
func (rt *Routes) linkOf(ctx context.Context, id int64) *bridgekit.Link {
	link, err := rt.Links.Get(ctx, id)
	if err != nil {
		return nil
	}

	return &link
}

// relinked runs Relinked; the link change stands either way.
func (rt *Routes) relinked(ctx context.Context, id int64, before *bridgekit.Link) {
	if rt.Relinked == nil {
		return
	}

	if err := rt.Relinked(ctx, id, before); err != nil {
		rt.log().Warn("could not move the spool's printer mark in spoolbook", "spool", id, "error", err)
	}
}

// SpoolRow is a Materials spool with its link, if any.
type SpoolRow struct {
	bridge.MaterialsSpool
	Link *spoolbook.Spool `json:"link,omitempty"`
	// LinkMovedTo is where the linked spool is now, when a merge or rename
	// in spoolbook retired the path the link names.
	LinkMovedTo string `json:"link_moved_to,omitempty"`
}

func (rt *Routes) rows(ctx context.Context, principal string) ([]SpoolRow, error) {
	links, err := rt.Links.List(ctx)
	if err != nil {
		return nil, err
	}

	linked := map[int64]spoolbook.Spool{}
	for _, l := range links {
		linked[l.OutsideSpool] = l.Spool
	}

	moves := rt.movesNow()

	spools, err := rt.Spools.Spools(ctx, principal)
	if err != nil {
		return nil, err
	}

	rows := make([]SpoolRow, 0, len(spools))
	seen := map[int64]bool{}
	for _, s := range spools {
		row := SpoolRow{MaterialsSpool: s}
		if l, ok := linked[s.ID]; ok {
			row.Link, row.LinkMovedTo = &l, moves[l.String()]
		}

		seen[s.ID] = true
		rows = append(rows, row)
	}

	// a link whose spool Materials no longer lists
	for id, l := range linked {
		if !seen[id] {
			rows = append(rows, SpoolRow{MaterialsSpool: bridge.MaterialsSpool{ID: id}, Link: &l, LinkMovedTo: moves[l.String()]})
		}
	}

	sort.SliceStable(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })

	return rows, nil
}

func (rt *Routes) listSpools(w http.ResponseWriter, r *http.Request) {
	rows, err := rt.rows(r.Context(), routesapi.PrincipalOf(r))
	if err != nil {
		refuse(w, http.StatusBadGateway, "materials", "Can't read Materials' spools. Start Materials, then try again.")
		return
	}

	answer(w, http.StatusOK, map[string]any{"spools": rows})
}

// Status is what the module is doing.
type Status struct {
	Spoolbook string `json:"spoolbook"`
	// Library is the library spoolbook says the token belongs to, once it
	// has taken the token.
	Library *LibraryName `json:"library,omitempty"`
	// Setup is set while the settings keep anything from going: a token or
	// library not entered yet, or one spoolbook refuses. It says what to fix.
	Setup string `json:"setup,omitempty"`
	// SetupCode is "token-scope" when Setup is about the token's Access, so
	// the page words it itself.
	SetupCode string `json:"setup_code,omitempty"`
	// Paused is set while spoolbook refuses the setup (token, role, address):
	// nothing goes until a send works or the settings change.
	Paused *bridgekit.Pause `json:"paused,omitempty"`
	// Converting is set while the stored links and queue can't be converted
	// on start: nothing is sent until they are.
	Converting string            `json:"converting,omitempty"`
	Pending    []bridgekit.Entry `json:"pending"`
	Printing   []bridge.Job      `json:"printing"`
}

func (rt *Routes) status(w http.ResponseWriter, r *http.Request) {
	pending, err := rt.Outbox.Pending(r.Context())
	if err != nil {
		refuse(w, http.StatusBadGateway, "store", "Can't read the queue. Try again.")
		return
	}

	jobs, err := rt.Jobs(r.Context())
	if err != nil {
		refuse(w, http.StatusBadGateway, "store", "Can't read the prints. Try again.")
		return
	}

	paused, err := rt.Outbox.Active(r.Context())
	if err != nil {
		refuse(w, http.StatusBadGateway, "store", "Can't read the queue. Try again.")
		return
	}

	why, code := rt.Setup(), ""
	if why == setup.TokenScope {
		code = twins.CodeTokenScope
	}

	answer(w, http.StatusOK, Status{Spoolbook: rt.Host(), Library: rt.libraryName(), Setup: why, SetupCode: code, Converting: rt.convertingNow(), Paused: paused, Pending: pending, Printing: jobs})
}

// log is Log, or slog's default when it's nil.
func (rt *Routes) log() *slog.Logger {
	if rt.Log == nil {
		return slog.Default()
	}

	return rt.Log
}
