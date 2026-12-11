// Package pairing connects the module to a spoolbook library without anyone
// copying a token: the module asks spoolbook for a code, the person enters it
// in spoolbook and picks a library, and the module polls for the token
// (spoolbook's device pairing, RFC 8628's shape). Disconnecting deletes the
// token in spoolbook.
//
// The token and the device code stay in the module's store: neither is
// returned by a route, logged, or put in an error.
package pairing

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/unstable-studios/spoolbook-connect/pkg/bridgekit"
	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

// Store keys.
const (
	pairedKey  = "pairing"
	pendingKey = "pairing/pending"
	// revokePrefix holds one record per token to delete in spoolbook.
	revokePrefix = "pairing/revoke/"
	installKey   = "pairing/install"
)

// ServerName names the token in spoolbook.
const ServerName = "Prusa Connect Local"

// Paired is the library the module is paired with.
type Paired struct {
	URL         string    `json:"url"`
	Token       string    `json:"token"`
	Library     string    `json:"library"`
	LibraryName string    `json:"library_name"`
	At          time.Time `json:"at"`
}

type pending struct {
	URL             string    `json:"url"`
	DeviceCode      string    `json:"device_code"`
	UserCode        string    `json:"user_code"`
	VerificationURI string    `json:"verification_uri"`
	Expires         time.Time `json:"expires"`
	Interval        int       `json:"interval"`
}

type revoke struct {
	URL     string `json:"url"`
	Token   string `json:"token"`
	Library string `json:"library"`
}

// States a View is in.
const (
	None     = "none"
	Pending  = "pending"
	Linked   = "paired"
	Settings = "settings"
)

// Why a pairing ended without a token.
const (
	Expired = "expired"
	Denied  = "denied"
)

// View is what GET /pairing answers: never the token or the device code.
type View struct {
	State           string    `json:"state"`
	Host            string    `json:"host,omitempty"`
	UserCode        string    `json:"user_code,omitempty"`
	VerificationURI string    `json:"verification_uri,omitempty"`
	Expires         time.Time `json:"expires,omitzero"`
	Library         string    `json:"library,omitempty"`
	LibraryName     string    `json:"library_name,omitempty"`
	// Ended says why the last code gave no token: expired or denied.
	Ended string `json:"ended,omitempty"`
}

// Errors the routes answer.
var (
	// ErrSettings refuses pairing while a token is entered in Settings.
	ErrSettings = errors.New("pairing: the token in Settings is used")
	// ErrNotPaired refuses a disconnect with nothing paired.
	ErrNotPaired = errors.New("pairing: not paired")
	// ErrPaired refuses a new code while paired: disconnect first.
	ErrPaired = errors.New("pairing: already paired")
)

// Manager pairs, keeps the pairing and disconnects.
type Manager struct {
	KV bridgekit.KV
	// URL is the spoolbook address from Settings.
	URL string
	// FromSettings is set when Settings hold a token: it wins, and pairing
	// is refused.
	FromSettings bool
	// Connect starts sending with a pairing; Disconnect stops it.
	Connect    func(Paired)
	Disconnect func()
	// Pairer and Client make the spoolbook clients; tests swap them.
	Pairer func(url string) (*spoolbook.Pairer, error)
	Client func(url, token, library string) (*spoolbook.Client, error)
	Log    *slog.Logger
	Now    func() time.Time
	// Wait is how long to sleep between polls; tests swap it.
	Wait func(ctx context.Context, d time.Duration) bool

	// mu holds the pending code's swaps: a poll for an older code neither
	// pairs nor ends the newer one.
	mu       sync.Mutex
	poll     context.CancelFunc
	ended    string
	revoking bool
}

func (m *Manager) now() time.Time {
	if m.Now == nil {
		return time.Now()
	}

	return m.Now()
}

func (m *Manager) log() *slog.Logger {
	if m.Log == nil {
		return slog.Default()
	}

	return m.Log
}

func (m *Manager) wait(ctx context.Context, d time.Duration) bool {
	if m.Wait != nil {
		return m.Wait(ctx, d)
	}

	t := time.NewTimer(d)
	defer t.Stop()

	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (m *Manager) pairer(url string) (*spoolbook.Pairer, error) {
	if m.Pairer != nil {
		return m.Pairer(url)
	}

	return spoolbook.NewPairer(url)
}

func (m *Manager) client(url, token, library string) (*spoolbook.Client, error) {
	if m.Client != nil {
		return m.Client(url, token, library)
	}

	return spoolbook.New(url, token, library)
}

// Load reads the pairing, nil for none.
func (m *Manager) Load(ctx context.Context) (*Paired, error) {
	var p Paired

	err := bridgekit.GetJSON(ctx, m.KV, pairedKey, &p)
	if errors.Is(err, bridgekit.ErrNotFound) {
		return nil, nil
	}

	if err != nil {
		return nil, err
	}

	return &p, nil
}

// Resume, on start, connects a kept pairing, polls a code still pending, and
// retries a revoke spoolbook didn't take. It returns at once; ctx bounds the
// work it starts.
func (m *Manager) Resume(ctx context.Context) error {
	m.startRevoke(ctx)

	if m.FromSettings {
		return nil
	}

	p, err := m.Load(ctx)
	if err != nil {
		return err
	}

	if p != nil {
		m.Connect(*p)
		return nil
	}

	var pend pending

	err = bridgekit.GetJSON(ctx, m.KV, pendingKey, &pend)
	if errors.Is(err, bridgekit.ErrNotFound) {
		return nil
	}

	if err != nil {
		return err
	}

	m.startPoll(ctx, pend)

	return nil
}

// View is where pairing stands.
func (m *Manager) View(ctx context.Context) (View, error) {
	if m.FromSettings {
		return View{State: Settings}, nil
	}

	p, err := m.Load(ctx)
	if err != nil {
		return View{}, err
	}

	if p != nil {
		return View{State: Linked, Host: hostOf(p.URL), Library: p.Library, LibraryName: p.LibraryName}, nil
	}

	var pend pending

	err = bridgekit.GetJSON(ctx, m.KV, pendingKey, &pend)

	m.mu.Lock()
	ended := m.ended
	m.mu.Unlock()

	switch {
	case errors.Is(err, bridgekit.ErrNotFound):
		return View{State: None, Host: hostOf(m.URL), Ended: ended}, nil
	case err != nil:
		return View{}, err
	case !pend.Expires.After(m.now()):
		return View{State: None, Host: hostOf(m.URL), Ended: Expired}, nil
	}

	return View{
		State: Pending, Host: hostOf(pend.URL), UserCode: pend.UserCode,
		VerificationURI: pend.VerificationURI, Expires: pend.Expires,
	}, nil
}

// Begin asks spoolbook for a code and polls for the token in the background
// (bounded by ctx, which should outlive the request). A code already
// pending is replaced.
func (m *Manager) Begin(ctx, background context.Context) (View, error) {
	if m.FromSettings {
		return View{}, ErrSettings
	}

	if p, err := m.Load(ctx); err != nil {
		return View{}, err
	} else if p != nil {
		return View{}, ErrPaired
	}

	pairer, err := m.pairer(m.URL)
	if err != nil {
		return View{}, err
	}

	install, err := m.install(ctx)
	if err != nil {
		return View{}, err
	}

	start, err := pairer.Start(ctx, ServerName, install)
	if err != nil {
		return View{}, err
	}

	pend := pending{
		URL: m.URL, DeviceCode: start.DeviceCode, UserCode: start.UserCode,
		VerificationURI: start.VerificationURI, Interval: start.Interval,
		Expires: m.now().Add(time.Duration(start.ExpiresIn) * time.Second),
	}

	m.mu.Lock()
	// a code approved while this one was asked for paired in the meantime
	if p, lerr := m.Load(ctx); lerr != nil || p != nil {
		m.mu.Unlock()
		return View{}, cmp.Or(lerr, ErrPaired)
	}

	err = bridgekit.PutJSON(ctx, m.KV, pendingKey, pend)
	if err == nil {
		m.ended = ""
	}
	m.mu.Unlock()

	if err != nil {
		return View{}, err
	}

	m.startPoll(background, pend)

	return m.View(ctx)
}

// Cancel stops a pending code.
func (m *Manager) Cancel(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.poll != nil {
		m.poll()
		m.poll = nil
	}

	return ignoreMissing(m.KV.Delete(ctx, pendingKey))
}

// current says code is still the pending one. Call with mu held.
func (m *Manager) current(ctx context.Context, code string) bool {
	var pend pending

	return bridgekit.GetJSON(ctx, m.KV, pendingKey, &pend) == nil && pend.DeviceCode == code
}

func (m *Manager) startPoll(ctx context.Context, pend pending) {
	m.mu.Lock()
	if m.poll != nil {
		m.poll()
	}

	pctx, cancel := context.WithDeadline(ctx, pend.Expires)
	m.poll = cancel
	m.mu.Unlock()

	go m.pollLoop(pctx, cancel, pend)
}

func (m *Manager) pollLoop(ctx context.Context, cancel context.CancelFunc, pend pending) {
	defer cancel()

	pairer, err := m.pairer(pend.URL)
	if err != nil {
		m.log().Warn("can't pair with that address", "error", err)
		return
	}

	every := time.Duration(pend.Interval) * time.Second

	for m.wait(ctx, every) {
		got, err := pairer.Token(ctx, pend.DeviceCode)

		switch {
		case errors.Is(err, spoolbook.ErrPairPending):
			continue
		case errors.Is(err, spoolbook.ErrPairSlow):
			every += spoolbook.SlowDown
			continue
		case errors.Is(err, spoolbook.ErrPairExpired), errors.Is(err, spoolbook.ErrPairDenied):
			m.end(ctx, pend.DeviceCode, map[bool]string{true: Denied, false: Expired}[errors.Is(err, spoolbook.ErrPairDenied)])
			return
		case retryAfter(err) > 0:
			// spoolbook asked to wait (429): wait as long before the next poll
			m.wait(ctx, retryAfter(err))
			continue
		case ctx.Err() != nil:
			continue // stopped or expired: the loop ends below
		case err != nil:
			// spoolbook down or refusing: keep polling until the code expires
			m.log().Warn("pairing poll failed", "error", err)
			continue
		}

		p := Paired{URL: pend.URL, Token: got.Token, Library: got.Library.ID, LibraryName: got.Library.Name, At: m.now()}

		// the pairing must outlive this poll's deadline
		store := context.WithoutCancel(ctx)

		m.mu.Lock()
		if held, lerr := m.Load(store); !m.current(store, pend.DeviceCode) || lerr != nil || held != nil {
			m.mu.Unlock()
			// a newer code or a cancel replaced this one: its token goes
			m.queueRevoke(store, p)

			return
		}

		err = bridgekit.PutJSON(store, m.KV, pairedKey, p)
		if err == nil {
			_ = ignoreMissing(m.KV.Delete(store, pendingKey))
		}
		m.mu.Unlock()

		if err != nil {
			m.log().Error("could not keep the pairing", "error", err)
			return
		}

		m.log().Info("paired with spoolbook", "host", hostOf(p.URL), "library", p.Library)
		m.Connect(p)

		return
	}

	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		m.end(ctx, pend.DeviceCode, Expired)
	}
}

// end ends code's pairing with why, unless a newer code replaced it.
func (m *Manager) end(ctx context.Context, code, why string) {
	ctx = context.WithoutCancel(ctx)

	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.current(ctx, code) {
		return
	}

	m.ended = why
	_ = ignoreMissing(m.KV.Delete(ctx, pendingKey))
}

// Unpair stops sending, forgets the pairing, and deletes its token in
// spoolbook, now or, if spoolbook can't be reached, by retrying in the
// background.
func (m *Manager) Unpair(ctx, background context.Context) error {
	if m.FromSettings {
		return ErrSettings
	}

	p, err := m.Load(ctx)
	if err != nil {
		return err
	}

	if p == nil {
		return ErrNotPaired
	}

	// keep the token to revoke before forgetting it, so a crash between
	// the two still revokes it
	if err := bridgekit.PutJSON(ctx, m.KV, revokeKeyOf(p.Token), revoke{URL: p.URL, Token: p.Token, Library: p.Library}); err != nil {
		return err
	}

	if err := m.KV.Delete(ctx, pairedKey); err != nil {
		return err
	}

	m.Disconnect()
	m.startRevoke(background)

	return nil
}

// revokeKeyOf is one token's revoke record: a hash, never the token.
func revokeKeyOf(token string) string {
	sum := sha256.Sum256([]byte(token))
	return revokePrefix + hex.EncodeToString(sum[:16])
}

// queueRevoke deletes a token this module won't use.
func (m *Manager) queueRevoke(ctx context.Context, p Paired) {
	if err := bridgekit.PutJSON(ctx, m.KV, revokeKeyOf(p.Token), revoke{URL: p.URL, Token: p.Token, Library: p.Library}); err != nil {
		m.log().Error("could not keep a token to delete", "error", err)
		return
	}

	m.startRevoke(ctx)
}

// startRevoke runs the revoke loop, one at a time: a running loop picks up
// a record added since on its next pass.
func (m *Manager) startRevoke(ctx context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.revoking {
		return
	}

	m.revoking = true

	go m.revokeLoop(ctx)
}

// RevokeMax caps the wait between revoke attempts.
const RevokeMax = 6 * time.Hour

func (m *Manager) revokeLoop(ctx context.Context) {
	wait := 15 * time.Second

	for {
		// listed under mu: a record added after an empty list starts a
		// new loop
		m.mu.Lock()
		keys, err := m.KV.List(ctx, revokePrefix)
		if err == nil && len(keys) == 0 || ctx.Err() != nil {
			m.revoking = false
			m.mu.Unlock()

			return
		}
		m.mu.Unlock()

		failed := err != nil

		for _, k := range keys {
			var r revoke
			if err := bridgekit.GetJSON(ctx, m.KV, k, &r); err != nil {
				// listed but unreadable: wait rather than spin
				failed = true
				continue
			}

			if err := m.revokeOnce(ctx, r); err != nil {
				m.log().Warn("could not delete a token in spoolbook; trying again", "error", err, "in", wait)
				failed = true

				continue
			}

			_ = ignoreMissing(m.KV.Delete(ctx, k))
			m.log().Info("token deleted in spoolbook", "host", hostOf(r.URL))
		}

		if !failed {
			continue
		}

		if !m.wait(ctx, wait) {
			m.mu.Lock()
			m.revoking = false
			m.mu.Unlock()

			return
		}

		wait = min(wait*2, RevokeMax)
	}
}

func (m *Manager) revokeOnce(ctx context.Context, r revoke) error {
	c, err := m.client(r.URL, r.Token, r.Library)
	if err != nil {
		return nil // nothing spoolbook would take: nothing to revoke
	}

	return c.Revoke(ctx)
}

func (m *Manager) install(ctx context.Context) (string, error) {
	var id string

	err := bridgekit.GetJSON(ctx, m.KV, installKey, &id)
	if err == nil && id != "" {
		return id, nil
	}

	if err != nil && !errors.Is(err, bridgekit.ErrNotFound) {
		return "", err
	}

	raw := make([]byte, 16)
	_, _ = rand.Read(raw)
	id = hex.EncodeToString(raw)

	return id, bridgekit.PutJSON(ctx, m.KV, installKey, id)
}

func hostOf(url string) string {
	if p, err := spoolbook.NewPairer(url); err == nil {
		return p.Host()
	}

	return ""
}

func ignoreMissing(err error) error {
	if errors.Is(err, bridgekit.ErrNotFound) {
		return nil
	}

	return err
}

func retryAfter(err error) time.Duration {
	var e *spoolbook.Error
	if errors.As(err, &e) {
		return e.RetryAfter
	}

	return 0
}
