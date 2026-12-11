package connect

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/routesapi"

	"github.com/unstable-studios/spoolbook-connect/internal/bridge"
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
	// Log is where a failed Relinked goes; slog's default when nil.
	Log    *slog.Logger
	Spools SpoolLister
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
	mux.HandleFunc("GET /status", rt.status)
	mux.HandleFunc("GET /page", rt.page)
	mux.HandleFunc("POST /page", rt.pagePost)

	return mux
}

type problem struct {
	Code  string `json:"code"`
	Title string `json:"title"`
}

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func refuse(w http.ResponseWriter, status int, code, title string) {
	answer(w, status, problem{Code: "spoolbook-connect/" + code, Title: title})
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
			refuse(w, http.StatusBadGateway, "store", "Can't read this module's store. Try again.")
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
		refuse(w, http.StatusBadGateway, "store", "Can't read this module's store. Try again.")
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

	link := bridgekit.Link{OutsideSpool: id, Spool: body}
	before := rt.linkOf(r.Context(), id)
	if err := rt.Links.Put(r.Context(), link); err != nil {
		refuse(w, http.StatusBadRequest, "link", err.Error())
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
		log := rt.Log
		if log == nil {
			log = slog.Default()
		}

		log.Warn("could not move the spool's printer mark in spoolbook", "spool", id, "error", err)
	}
}

// SpoolRow is a Materials spool with its link, if any.
type SpoolRow struct {
	bridge.MaterialsSpool
	Link *spoolbook.Spool `json:"link,omitempty"`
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

	spools, err := rt.Spools.Spools(ctx, principal)
	if err != nil {
		return nil, err
	}

	rows := make([]SpoolRow, 0, len(spools))
	seen := map[int64]bool{}
	for _, s := range spools {
		row := SpoolRow{MaterialsSpool: s}
		if l, ok := linked[s.ID]; ok {
			row.Link = &l
		}

		seen[s.ID] = true
		rows = append(rows, row)
	}

	// a link whose spool Materials no longer lists
	for id, l := range linked {
		if !seen[id] {
			rows = append(rows, SpoolRow{MaterialsSpool: bridge.MaterialsSpool{ID: id}, Link: &l})
		}
	}

	sort.SliceStable(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })

	return rows, nil
}

func (rt *Routes) listSpools(w http.ResponseWriter, r *http.Request) {
	rows, err := rt.rows(r.Context(), routesapi.PrincipalOf(r))
	if err != nil {
		refuse(w, http.StatusBadGateway, "materials", "Can't read Materials' spools. Is Materials installed and running?")
		return
	}

	answer(w, http.StatusOK, map[string]any{"spools": rows})
}

// Status is what the module is doing.
type Status struct {
	Spoolbook string `json:"spoolbook"`
	// Setup is set while the settings keep anything from going: a token or
	// library not entered yet, or one spoolbook refuses. It says what to fix.
	Setup string `json:"setup,omitempty"`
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

	answer(w, http.StatusOK, Status{Spoolbook: rt.Host(), Setup: rt.Setup(), Converting: rt.convertingNow(), Paused: paused, Pending: pending, Printing: jobs})
}

//go:embed page.html
var pageHTML string

var pageTemplate = template.Must(template.New("page").Parse(pageHTML))

type pageData struct {
	Host    string
	Setup   string
	Rows    []SpoolRow
	Pending int
	Paused  *bridgekit.Pause
	Token   string
	Error   string
	Notice  string
}

// pageCSP allows the page's own inline styles and form posts to itself only.
// The host may drop it (it keeps its own security headers); it's sent anyway.
const pageCSP = "default-src 'none'; style-src 'unsafe-inline'; img-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

func (rt *Routes) render(w http.ResponseWriter, r *http.Request, status int, notice, failure string) {
	data := pageData{Host: rt.Host(), Setup: rt.Setup(), Notice: notice, Error: failure}

	token, err := rt.formToken(r.Context(), routesapi.PrincipalOf(r))
	if err != nil && data.Error == "" {
		data.Error = "Can't read this module's store. Try again."
	}

	data.Token = token

	if paused, err := rt.Outbox.Active(r.Context()); err == nil {
		data.Paused = paused
	}

	rows, err := rt.rows(r.Context(), routesapi.PrincipalOf(r))
	if err != nil && data.Error == "" {
		data.Error = "Can't read Materials' spools. Is Materials installed and running?"
	}

	data.Rows = rows

	if pending, err := rt.Outbox.Pending(r.Context()); err == nil {
		data.Pending = len(pending)
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	noStore(w)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", pageCSP)
	w.WriteHeader(status)
	_ = pageTemplate.Execute(w, data)
}

func (rt *Routes) page(w http.ResponseWriter, r *http.Request) {
	rt.render(w, r, http.StatusOK, "", "")
}

// pagePost takes the page's forms. The host passes no redirect, so it answers
// the page itself.
func (rt *Routes) pagePost(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseForm(); err != nil {
		rt.render(w, r, http.StatusBadRequest, "", "Can't read the form.")
		return
	}

	principal := routesapi.PrincipalOf(r)
	if principal == "" {
		rt.render(w, r, http.StatusForbidden, "", "Sign in to Connect.")
		return
	}

	if ok, err := rt.tokenOK(r.Context(), principal, r.PostForm.Get("token")); err != nil || !ok {
		rt.render(w, r, http.StatusForbidden, "", "Reload the page and try again.")
		return
	}

	id, err := rt.Links.ParseID(r.PostForm.Get("materials_spool"))
	if err != nil {
		rt.render(w, r, http.StatusBadRequest, "", "Pick a Materials spool.")
		return
	}

	switch r.PostForm.Get("action") {
	case "link":
		spool, err := parseSpoolbookRef(r.PostForm.Get("spoolbook"))
		before := rt.linkOf(r.Context(), id)
		if err == nil {
			err = rt.Links.Put(r.Context(), bridgekit.Link{OutsideSpool: id, Spool: spool})
		}

		if err != nil {
			rt.render(w, r, http.StatusBadRequest, "", "Enter the spoolbook spool as brand/filament/spool.")
			return
		}

		rt.relinked(r.Context(), id, before)

		rt.render(w, r, http.StatusOK, "Linked.", "")
	case "unlink":
		before := rt.linkOf(r.Context(), id)
		if err := rt.Links.Delete(r.Context(), id); err != nil && !errors.Is(err, bridgekit.ErrNotFound) {
			rt.render(w, r, http.StatusBadGateway, "", "Can't remove the link. Try again.")
			return
		}

		rt.relinked(r.Context(), id, before)

		rt.render(w, r, http.StatusOK, "Unlinked.", "")
	default:
		rt.render(w, r, http.StatusBadRequest, "", "Unknown action.")
	}
}

// parseSpoolbookRef reads brand/filament/spool, or a spool page's address
// in spoolbook (…/app/spool/<brand>/<filament>/<spool>).
func parseSpoolbookRef(s string) (spoolbook.Spool, error) {
	s = strings.TrimSpace(s)
	if u, err := url.Parse(s); err == nil && u.Scheme != "" {
		s = u.Path
	}

	s, _, _ = strings.Cut(s, "?")
	parts := strings.Split(strings.Trim(s, "/"), "/")
	if len(parts) < 3 {
		return spoolbook.Spool{}, errors.New("want brand/filament/spool")
	}

	parts = parts[len(parts)-3:]
	spool := spoolbook.Spool{Brand: parts[0], Filament: parts[1], Spool: parts[2]}

	return spool, spool.Validate()
}
