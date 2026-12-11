package spoolbook

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"time"
)

// Pairing is how a server gets a library token without anyone copying one:
// spoolbook's device pairing, RFC 8628's shape
// (https://www.rfc-editor.org/rfc/rfc8628). The server asks for a code, the
// person types it in spoolbook and picks a library, and the server polls for
// the token.

// PairStart is POST /api/pair's answer. DeviceCode is a secret: it redeems
// the token, so it is never shown, logged or returned.
type PairStart struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURI string `json:"verification_uri"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
}

// Paired is POST /api/pair/token's answer once approved.
type Paired struct {
	Token   string `json:"token"`
	Library struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"library"`
}

// The poll's refusals (RFC 8628 §3.5).
var (
	ErrPairPending = errors.New("spoolbook: pairing not approved yet")
	ErrPairSlow    = errors.New("spoolbook: pairing polled too fast")
	ErrPairExpired = errors.New("spoolbook: pairing ended")
	ErrPairDenied  = errors.New("spoolbook: pairing denied")
)

// MaxServerName and MaxInstall are spoolbook's bounds on what a server sends.
const (
	MaxServerName = 60
	MaxInstall    = 100
)

var userCodeFormat = regexp.MustCompile(`^[A-Z]{4}-[A-Z]{4}$`)

// Pairer pairs with the spoolbook at an address. It sends no token.
type Pairer struct{ c *Client }

// NewPairer checks the address as New does.
func NewPairer(baseURL string) (*Pairer, error) {
	base, err := ParseBaseURL(baseURL)
	if err != nil {
		return nil, err
	}

	return &Pairer{c: &Client{base: base, http: NewHTTPClient()}}, nil
}

// WithHTTP swaps the HTTP client, for tests.
func (p *Pairer) WithHTTP(h *http.Client) *Pairer {
	p.c.WithHTTP(h)
	return p
}

// Host is the host it pairs with.
func (p *Pairer) Host() string { return p.c.base.Host }

// Start asks for a code. name names the token in spoolbook; install tells
// this server from another.
func (p *Pairer) Start(ctx context.Context, name, install string) (PairStart, error) {
	var out PairStart

	err := p.c.do(ctx, http.MethodPost, p.c.base.JoinPath("api", "pair"),
		map[string]string{"name": name, "install": install}, 16<<10, &out)
	if err != nil {
		return PairStart{}, err
	}

	if out.DeviceCode == "" || !userCodeFormat.MatchString(out.UserCode) || out.ExpiresIn <= 0 {
		return PairStart{}, &Error{Class: Permanent, Status: http.StatusOK, Err: errors.New("the answer isn't a pairing")}
	}

	// the page draws it as a link: only an address on the spoolbook paired with
	if u, err := ParseBaseURL(out.VerificationURI); err != nil || u.Host != p.c.base.Host || u.Scheme != p.c.base.Scheme {
		return PairStart{}, &Error{Class: Permanent, Status: http.StatusOK, Err: errors.New("the answer's verification address isn't on this spoolbook")}
	}

	if out.Interval <= 0 {
		out.Interval = 5
	}

	return out, nil
}

// Token polls once. It answers ErrPairPending or ErrPairSlow until the
// person approves, ErrPairExpired or ErrPairDenied when it can't be, and
// otherwise an *Error as Self's.
func (p *Pairer) Token(ctx context.Context, deviceCode string) (Paired, error) {
	var out Paired

	err := p.c.do(ctx, http.MethodPost, p.c.base.JoinPath("api", "pair", "token"),
		map[string]string{"device_code": deviceCode}, 16<<10, &out)

	var e *Error
	if errors.As(err, &e) && e.Status == http.StatusBadRequest {
		switch e.Code {
		case "authorization_pending":
			return Paired{}, ErrPairPending
		case "slow_down":
			return Paired{}, ErrPairSlow
		case "access_denied":
			return Paired{}, ErrPairDenied
		case "expired_token", "invalid_request":
			// invalid_request: a code spoolbook won't ever take
			return Paired{}, ErrPairExpired
		}
	}

	if err != nil {
		return Paired{}, err
	}

	if !TokenFormat.MatchString(out.Token) || !LibraryFormat.MatchString(out.Library.ID) {
		return Paired{}, &Error{Class: Permanent, Status: http.StatusOK, Err: errors.New("the answer isn't a token")}
	}

	return out, nil
}

// SlowDown is RFC 8628's step for slow_down.
const SlowDown = 5 * time.Second

// Revoke deletes the client's own token in spoolbook: a disconnect. A
// token spoolbook no longer takes counts as revoked.
func (c *Client) Revoke(ctx context.Context) error {
	err := c.do(ctx, http.MethodDelete, c.base.JoinPath("api", "libraries", c.library, "tokens", "self"), nil, 16<<10, nil)

	var e *Error
	if errors.As(err, &e) && (e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden || e.Status == http.StatusNotFound) {
		return nil
	}

	return err
}
