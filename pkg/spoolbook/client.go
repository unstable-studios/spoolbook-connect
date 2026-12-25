// Package spoolbook is the client for spoolbook's library-token API, with
// Authorization: Bearer sbk_<id>_<secret>:
//
//   - POST /api/libraries/<library>/spools/<brand>/<filament>/<spool> records
//     a spool's amount left, its prints, and the printer tool it is on.
//   - GET /api/libraries/<library>/token says who the token is.
//   - GET /api/libraries/<library>/spools lists the library's spools.
package spoolbook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// TokenFormat is a library token, as spoolbook issues it.
var TokenFormat = regexp.MustCompile(`^sbk_[0-9a-f]{16}_[A-Za-z0-9_-]{43}$`)

// LibraryFormat is a library id.
var LibraryFormat = regexp.MustCompile(`^[A-Za-z0-9_-]{16,64}$`)

// SlugFormat is a brand, filament or spool id in a path.
var SlugFormat = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)

// PrintIDFormat is a print id spoolbook accepts.
var PrintIDFormat = regexp.MustCompile(`^[0-9a-f]{16,64}$`)

// MaxBodyBytes is the largest body spoolbook takes.
const MaxBodyBytes = 8 * 1024

// Spool names one spool in a spoolbook library.
type Spool struct {
	Brand    string `json:"brand"`
	Filament string `json:"filament"`
	Spool    string `json:"spool"`
}

// Validate checks each part against what spoolbook's route accepts.
func (s Spool) Validate() error {
	for _, part := range []struct{ name, value string }{
		{"brand", s.Brand}, {"filament", s.Filament}, {"spool", s.Spool},
	} {
		if !SlugFormat.MatchString(part.value) || len(part.value) > 100 {
			return fmt.Errorf("%s %q is not a Spoolbook ID", part.name, part.value)
		}
	}

	return nil
}

func (s Spool) String() string { return s.Brand + "/" + s.Filament + "/" + s.Spool }

// Print is one print, history on the spool.
type Print struct {
	Print string  `json:"print"`
	Tool  *int    `json:"tool,omitempty"`
	Date  string  `json:"date,omitempty"`
	Grams float64 `json:"grams"`
	File  string  `json:"file,omitempty"`
	Again bool    `json:"again,omitempty"`
	// At is when it finished (Stamp), where that isn't Update.At.
	At string `json:"at,omitempty"`
}

// Loaded says a spool went on a printer's tool: spoolbook sets the spool's
// on_printer, unless it holds a later one.
type Loaded struct {
	// Printer is the bridge's id for the printer.
	Printer string `json:"printer"`
	// Name is what people call the printer, for spoolbook to show.
	Name string `json:"name,omitempty"`
	Tool int    `json:"tool"`
	// At is when, RFC 3339 in UTC to the millisecond (Stamp).
	At string `json:"at"`
}

// Unloaded says a spool came off a printer's tool: spoolbook clears the
// spool's on_printer if it still names that printer and tool.
type Unloaded struct {
	Printer string `json:"printer"`
	Tool    int    `json:"tool"`
	At      string `json:"at"`
}

// MaxPrinterLen is the longest printer id or name spoolbook takes.
const MaxPrinterLen = 100

// Stamp is a time as Loaded, Unloaded, Print and Update carry it: UTC, to the
// millisecond, so two changes in one second keep their order.
func Stamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

// Update is the request body. With both fields, Remaining is the amount left
// and Print is history only. Loaded and Unloaded go on their own.
type Update struct {
	Remaining *float64 `json:"remaining,omitempty"`
	Print     *Print   `json:"print,omitempty"`
	// At is when Remaining was so (Stamp): spoolbook keeps an amount set or
	// weighed since. Empty means as it arrives. A spoolbook from before the
	// times ignores them.
	At       string    `json:"at,omitempty"`
	Loaded   *Loaded   `json:"loaded,omitempty"`
	Unloaded *Unloaded `json:"unloaded,omitempty"`
	// Finished true marks the spool used up now; false brings it back.
	Finished *bool `json:"finished,omitempty"`
}

// Result is what a successful write answers.
type Result struct {
	Revision int `json:"revision"`
	// Changed is false when spoolbook saved nothing.
	Changed bool `json:"changed"`
	// Date is spoolbook's clock as it answered, to the second (the Date
	// header), zero for none.
	Date time.Time `json:"-"`
	// Spool is the spool as it is now. Its amount isn't the one sent where it
	// was set, or a print counted, after Update.At.
	Spool struct {
		Remaining *float64 `json:"remaining"`
		// RemainingAt is when its amount was set, by spoolbook's clock where
		// the update that set it had no time. Text, so that one in another
		// form doesn't make the whole answer unreadable.
		RemainingAt string `json:"remaining_at"`
		// Prints are the prints the spool counts.
		Prints []CountedPrint `json:"prints"`
	} `json:"spool"`
}

// CountedPrint is a print as the spool holds it.
type CountedPrint struct {
	Print string `json:"print"`
	Tool  int    `json:"tool"`
	// Repeat is 2 for the second count of the same print (Print.Again), and
	// so on; 0 for the first.
	Repeat int `json:"repeat"`
	// At is when it was counted, by spoolbook's clock where the update that
	// counted it had no time. Empty for one that doesn't say.
	At string `json:"at"`
}

// Class says what to do with a failed write.
type Class int

const (
	// Retry means try again later: 429, 5xx, 409 or the network.
	Retry Class = iota
	// Permanent means sending it again won't help: 400, 413, 422.
	Permanent
	// Pause means the setup is wrong until someone fixes it: 401 (token
	// revoked or rotated), 403 (limits, or the token maker's role) or a
	// redirect (spoolbook_url moved). Nothing can go until then.
	Pause
	// Missing is a 404: no such spool, perhaps not made in spoolbook yet.
	Missing
)

// MaxRetryAfter caps what a 429's Retry-After can ask for.
const MaxRetryAfter = time.Hour

// Error is a failed write.
type Error struct {
	Class Class
	// Status is the HTTP status, 0 for a network error.
	Status int
	// Code is spoolbook's error code, such as not_found.
	Code    string
	Message string
	// RetryAfter is what a 429 asked for, 0 when it said nothing.
	RetryAfter time.Duration
	// Location is where a redirect pointed, for Self.
	Location string
	Err      error
}

func (e *Error) Error() string {
	if e.Status == 0 {
		return fmt.Sprintf("spoolbook: %v", e.Err)
	}

	msg := fmt.Sprintf("Spoolbook answered %d", e.Status)
	if e.Code != "" {
		msg += " " + e.Code
	}

	if e.Message != "" {
		msg += ": " + e.Message
	}

	return msg
}

func (e *Error) Unwrap() error { return e.Err }

// Classify sorts a failed status.
func Classify(status int) Class {
	switch {
	case status == http.StatusTooManyRequests, status >= 500, status == http.StatusConflict,
		status == http.StatusRequestTimeout:
		return Retry
	case status == http.StatusUnauthorized, status == http.StatusForbidden, status >= 300 && status < 400:
		return Pause
	case status == http.StatusNotFound:
		return Missing
	default:
		return Permanent
	}
}

// Client writes to one library.
type Client struct {
	base    *url.URL
	token   string
	library string
	http    *http.Client
}

// Timeout bounds one request.
const Timeout = 30 * time.Second

// New checks the settings and returns a client. The token is never part of an
// error or a log line.
func New(baseURL, token, library string) (*Client, error) {
	base, err := ParseBaseURL(baseURL)
	if err != nil {
		return nil, err
	}

	if !TokenFormat.MatchString(token) {
		return nil, errors.New("token is not a Spoolbook library token (sbk_…)")
	}

	if !LibraryFormat.MatchString(library) {
		return nil, errors.New("library is not a Spoolbook library ID")
	}

	return &Client{base: base, token: token, library: library, http: NewHTTPClient()}, nil
}

// ParseBaseURL accepts https, or http for localhost only.
func ParseBaseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimRight(raw, "/"))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("spoolbook_url %q is not an address", raw)
	}

	local := u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"
	if u.Scheme != "https" && !(u.Scheme == "http" && local) {
		return nil, fmt.Errorf("spoolbook_url %q must be https", raw)
	}

	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("spoolbook_url %q must be a plain address", raw)
	}

	return u, nil
}

// NewHTTPClient has a timeout and follows no redirect: a redirect would carry
// the token somewhere the operator didn't name.
func NewHTTPClient() *http.Client {
	return &http.Client{
		Timeout: Timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// WithHTTP swaps the HTTP client, for tests. Redirects stay off.
func (c *Client) WithHTTP(h *http.Client) *Client {
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c.http = h

	return c
}

// Host is the host the client talks to.
func (c *Client) Host() string { return c.base.Host }

// SpoolPage is the address of one spool's page in spoolbook's web app. The
// library query opens the page in this library, whichever the browser last
// had open.
func (c *Client) SpoolPage(s Spool) string {
	page := c.base.JoinPath("app", "spool", s.Brand, s.Filament, s.Spool)
	page.RawQuery = url.Values{"library": {c.library}}.Encode()

	return page.String()
}

// Send makes one write. A failure is always an *Error.
func (c *Client) Send(ctx context.Context, spool Spool, update Update) (Result, error) {
	if err := spool.Validate(); err != nil {
		return Result{}, &Error{Class: Permanent, Err: err}
	}

	body, err := json.Marshal(update)
	if err != nil {
		return Result{}, &Error{Class: Permanent, Err: err}
	}

	if len(body) > MaxBodyBytes {
		return Result{}, &Error{Class: Permanent, Status: http.StatusRequestEntityTooLarge, Err: errors.New("body over 8 KB")}
	}

	target := c.base.JoinPath("api", "libraries", c.library, "spools", spool.Brand, spool.Filament, spool.Spool)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), bytes.NewReader(body))
	if err != nil {
		return Result{}, &Error{Class: Permanent, Err: err}
	}

	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "spoolbook-connect")

	res, err := c.http.Do(req)
	if err != nil {
		return Result{}, &Error{Class: Retry, Err: redact(err, c.token)}
	}
	defer res.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(res.Body, maxWriteAnswer))

	if res.StatusCode == http.StatusOK {
		var out Result
		if err := json.Unmarshal(raw, &out); err != nil {
			return Result{}, &Error{Class: Retry, Status: res.StatusCode, Err: fmt.Errorf("unreadable answer: %w", err)}
		}

		out.Date, _ = http.ParseTime(res.Header.Get("Date"))

		return out, nil
	}

	failure := &Error{Class: Classify(res.StatusCode), Status: res.StatusCode}
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		failure.Message = "redirected to " + res.Header.Get("Location") + "; set spoolbook_url to the final address"
	}

	var answer struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &answer) == nil {
		failure.Code, failure.Message = answer.Error, firstNonEmpty(answer.Message, failure.Message)
	}

	if res.StatusCode == http.StatusTooManyRequests {
		failure.RetryAfter = parseRetryAfter(res.Header.Get("Retry-After"), time.Now())
	}

	return Result{}, failure
}

// Self is who a library token is: GET /api/libraries/<library>/token.
type Self struct {
	Library struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"library"`
	Token struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		// Scope is what the token may do: ScopeUpdate, ScopeBridge or
		// ScopeStation. Empty from a spoolbook from before scopes.
		Scope string `json:"scope"`
	} `json:"token"`
}

// A library token's scopes. Twins need both listing the library's spools and
// adding spools, which only ScopeBridge allows.
const (
	// ScopeUpdate records amounts, prints and tools only.
	ScopeUpdate = "update"
	ScopeBridge = "bridge"
	// ScopeStation adds spools but can't list them.
	ScopeStation = "station"
)

// InsufficientScope says err is spoolbook refusing a call the token's scope
// doesn't allow.
func InsufficientScope(err error) bool {
	var e *Error

	return errors.As(err, &e) && e.Status == http.StatusForbidden && e.Code == "insufficient_scope"
}

// Library is a library's spools as a bridge reads them:
// GET /api/libraries/<library>/spools. Unchanged is set, and nothing else
// but Revision, when the revision asked for is still the library's.
type Library struct {
	Revision  int               `json:"revision"`
	Unchanged bool              `json:"unchanged,omitempty"`
	Filaments []LibraryFilament `json:"filaments,omitempty"`
	// Moved maps paths a merge or rename retired to where the spool is now.
	Moved []Move `json:"moved,omitempty"`
}

// LibraryFilament is one filament of a Library.
type LibraryFilament struct {
	// ID is "<brand>/<slug>".
	ID       string         `json:"id"`
	Brand    string         `json:"brand"`
	Name     string         `json:"name"`
	Material string         `json:"material"`
	OFD      string         `json:"ofd,omitempty"`
	Colors   []LibraryColor `json:"colors"`
	Spools   []LibrarySpool `json:"spools"`
}

// LibraryColor is one color of a filament.
type LibraryColor struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Swatch []string `json:"swatch,omitempty"`
	OFD    string   `json:"ofd,omitempty"`
	// OPT is the color's OpenPrintTag material UUID, when spoolbook knows it.
	OPT   string        `json:"opt,omitempty"`
	Sizes []LibrarySize `json:"sizes"`
}

// LibrarySize is one way a color is sold.
type LibrarySize struct {
	ID        string   `json:"id"`
	NetWeight *float64 `json:"net_weight,omitempty"`
	Codes     []string `json:"codes,omitempty"`
	OFD       string   `json:"ofd,omitempty"`
	// OPT is the size's OpenPrintTag package UUID, when spoolbook knows it.
	OPT string `json:"opt,omitempty"`
}

// LibrarySpool is one spool of a filament.
type LibrarySpool struct {
	ID        string   `json:"id"`
	Color     string   `json:"color,omitempty"`
	Size      string   `json:"size,omitempty"`
	Tag       string   `json:"tag,omitempty"`
	Remaining *float64 `json:"remaining,omitempty"`
	NetWeight *float64 `json:"net_weight,omitempty"`
	Finished  string   `json:"finished,omitempty"`
	Location  string   `json:"location,omitempty"`
	Lot       string   `json:"lot,omitempty"`
}

// Move is a spool path ("<brand>/<slug>/<spool>") and where it is now.
type Move struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// CreateTarget says where a created spool goes: an existing color, a color
// found or made from an OpenPrintTag material, or one made from fields.
// Exactly one of Color, OPT and Fields is set.
type CreateTarget struct {
	// Color is the filament, "<brand>/<slug>", with Variant its color.
	Color   string `json:"color,omitempty"`
	Variant string `json:"variant,omitempty"`
	Size    string `json:"size,omitempty"`
	// OPT is an OpenPrintTag material UUID, Package its package's.
	OPT     string        `json:"opt,omitempty"`
	Package string        `json:"package,omitempty"`
	Fields  *CreateFields `json:"fields,omitempty"`
}

// CreateFields describe a filament and color spoolbook doesn't have.
type CreateFields struct {
	Brand       string   `json:"brand"`
	Name        string   `json:"name"`
	Material    string   `json:"material"`
	Color       string   `json:"color"`
	Hex         string   `json:"hex,omitempty"`
	Density     *float64 `json:"density,omitempty"`
	Diameter    *float64 `json:"diameter,omitempty"`
	NetWeight   *float64 `json:"net_weight,omitempty"`
	EmptyWeight *float64 `json:"empty_weight,omitempty"`
}

// MaxCreate is the most spools one create request carries.
const MaxCreate = 50

// CreateSpool is one spool to create. Key is the bridge's id for the source
// spool: the same key in the same library answers the spool already made.
type CreateSpool struct {
	Key       string       `json:"key"`
	Target    CreateTarget `json:"target"`
	Remaining *float64     `json:"remaining,omitempty"`
	// At is when Remaining was so (Stamp), empty for as it arrives. A
	// spoolbook from before the times ignores it.
	At       string `json:"at,omitempty"`
	Tag      string `json:"tag,omitempty"`
	Location string `json:"location,omitempty"`
}

// CreateInvalid is the code for a value spoolbook doesn't take, such as an At
// ahead of its clock.
const CreateInvalid = "invalid"

// Created is what spoolbook did with one CreateSpool: its path, or why not.
type Created struct {
	Key     string `json:"key"`
	Path    string `json:"path,omitempty"`
	Created bool   `json:"created,omitempty"`
	Error   *struct {
		Code  string `json:"code"`
		Title string `json:"title"`
	} `json:"error,omitempty"`
}

// CreateResult answers a create request.
type CreateResult struct {
	Revision int       `json:"revision"`
	Spools   []Created `json:"spools"`
}

// maxWriteAnswer bounds the answer to a write. An update answers the whole
// spool, every print it had with it.
const maxWriteAnswer = 1 << 20

// Create makes up to MaxCreate spools in one request
// (POST /api/libraries/<library>/spools). A failure is an *Error, classed as
// Send's are; one spool spoolbook refuses comes back in its Created.
func (c *Client) Create(ctx context.Context, spools []CreateSpool) (CreateResult, error) {
	if len(spools) == 0 || len(spools) > MaxCreate {
		return CreateResult{}, &Error{Class: Permanent, Err: fmt.Errorf("create %d spools: send 1 to %d", len(spools), MaxCreate)}
	}

	var out CreateResult
	err := c.do(ctx, http.MethodPost, c.base.JoinPath("api", "libraries", c.library, "spools"),
		map[string]any{"spools": spools}, maxWriteAnswer, &out)

	return out, err
}

// MaxLibraryBytes bounds a library answer.
const MaxLibraryBytes = 8 << 20

// Self asks spoolbook who the token is, and writes nothing. A failure is an
// *Error: Retry when spoolbook can't answer (5xx, 429, 409, the network),
// Pause when it refuses the token or the address redirects, Permanent for any
// other answer, such as an address that isn't spoolbook.
func (c *Client) Self(ctx context.Context) (Self, error) {
	var out Self
	err := c.get(ctx, c.base.JoinPath("api", "libraries", c.library, "token"), 64<<10, &out)
	if err == nil && out.Library.ID == "" {
		err = &Error{Class: Permanent, Status: http.StatusOK, Err: errors.New("the answer names no library")}
	}

	return out, err
}

// Library reads the library's spools. since is the revision last read, 0
// for none; an answer for the same revision is Unchanged. Failures are
// classed as Self's.
func (c *Client) Library(ctx context.Context, since int) (Library, error) {
	target := c.base.JoinPath("api", "libraries", c.library, "spools")
	if since > 0 {
		target.RawQuery = url.Values{"since": {strconv.Itoa(since)}}.Encode()
	}

	var out Library
	err := c.get(ctx, target, MaxLibraryBytes, &out)

	return out, err
}

// get reads one JSON answer into out.
func (c *Client) get(ctx context.Context, target *url.URL, limit int64, out any) error {
	return c.do(ctx, http.MethodGet, target, nil, limit, out)
}

// do sends one request, with body as JSON when it isn't nil, and reads a 200
// answer into out.
func (c *Client) do(ctx context.Context, method string, target *url.URL, body any, limit int64, out any) error {
	var reader io.Reader

	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return &Error{Class: Permanent, Err: err}
		}

		reader = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, target.String(), reader)
	if err != nil {
		return &Error{Class: Permanent, Err: err}
	}

	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "spoolbook-connect")

	res, err := c.http.Do(req)
	if err != nil {
		return &Error{Class: Retry, Err: redact(err, c.token)}
	}
	defer res.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return &Error{Class: Retry, Status: res.StatusCode, Err: redact(err, c.token)}
	}

	if res.StatusCode == http.StatusNoContent && out == nil {
		return nil
	}

	if res.StatusCode == http.StatusOK {
		if int64(len(raw)) > limit {
			return &Error{Class: Permanent, Status: res.StatusCode, Err: fmt.Errorf("answer over %d bytes", limit)}
		}

		if err := json.Unmarshal(raw, out); err != nil {
			return &Error{Class: Permanent, Status: res.StatusCode, Err: fmt.Errorf("unreadable answer: %w", err)}
		}

		return nil
	}

	var answer struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(raw, &answer)

	failure := &Error{Class: Classify(res.StatusCode), Status: res.StatusCode, Code: answer.Error, Message: answer.Message}
	if failure.Class != Retry && failure.Class != Pause {
		failure.Class = Permanent
	}

	if res.StatusCode >= 300 && res.StatusCode < 400 {
		failure.Location = res.Header.Get("Location")
	}

	if res.StatusCode == http.StatusTooManyRequests {
		failure.RetryAfter = parseRetryAfter(res.Header.Get("Retry-After"), time.Now())
	}

	return failure
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}

	return b
}

// parseRetryAfter reads seconds or an HTTP date.
func parseRetryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}

	var d time.Duration
	if secs, err := strconv.Atoi(v); err == nil && secs >= 0 {
		d = time.Duration(min(secs, int(MaxRetryAfter/time.Second))) * time.Second
	} else if at, err := http.ParseTime(v); err == nil && at.After(now) {
		d = at.Sub(now)
	}

	return min(d, MaxRetryAfter)
}

// redact keeps the token out of an error, should a transport ever quote it.
func redact(err error, token string) error {
	if token == "" || !strings.Contains(err.Error(), token) {
		return err
	}

	return errors.New(strings.ReplaceAll(err.Error(), token, "sbk_…"))
}
