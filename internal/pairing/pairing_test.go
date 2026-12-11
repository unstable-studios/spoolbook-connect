package pairing

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/unstable-studios/spoolbook-connect/pkg/bridgekit"
	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

const (
	token   = "sbk_0123456789abcdef_abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ"
	library = "lib_0123456789abcdef"
)

// fakeSpoolbook answers pairing: pending until approved, then the token.
type fakeSpoolbook struct {
	mu       sync.Mutex
	polls    int
	approve  int // the poll that gets the token; 0 never
	answer   string
	revokes  atomic.Int32
	down     atomic.Bool
	started  []map[string]string
	authSeen []string
	foreign  bool
}

func (f *fakeSpoolbook) verify(r *http.Request) string {
	if f.foreign {
		return "javascript:alert(1)"
	}

	return "http://" + r.Host + "/app/pair"
}

func (f *fakeSpoolbook) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.authSeen = append(f.authSeen, r.Header.Get("Authorization"))
	raw, _ := io.ReadAll(r.Body)

	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/pair":
		var body map[string]string
		_ = json.Unmarshal(raw, &body)
		f.started = append(f.started, body)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"device_code": "secret-device", "user_code": "BCDF-GHJK",
			"verification_uri": f.verify(r), "expires_in": 600, "interval": 5,
		})
	case r.Method == http.MethodPost && r.URL.Path == "/api/pair/token":
		f.polls++
		if f.answer != "" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": f.answer})

			return
		}

		if f.approve == 0 || f.polls < f.approve {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "authorization_pending"})

			return
		}

		_ = json.NewEncoder(w).Encode(map[string]any{"token": token, "library": map[string]string{"id": library, "name": "Shop"}})
	case r.Method == http.MethodDelete && r.URL.Path == "/api/libraries/"+library+"/tokens/self":
		if f.down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}

		f.revokes.Add(1)
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

type harness struct {
	m         *Manager
	f         *fakeSpoolbook
	kv        *bridgekit.MemKV
	connected chan Paired
	stopped   atomic.Int32
}

func newHarness(t *testing.T, f *fakeSpoolbook) *harness {
	t.Helper()

	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)

	// httptest serves http on 127.0.0.1, which the client takes for local
	url := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	h := &harness{f: f, kv: bridgekit.NewMemKV(), connected: make(chan Paired, 1)}
	h.m = &Manager{
		KV: h.kv, URL: url,
		Connect:    func(p Paired) { h.connected <- p },
		Disconnect: func() { h.stopped.Add(1) },
		Pairer: func(u string) (*spoolbook.Pairer, error) {
			p, err := spoolbook.NewPairer(u)
			if err != nil {
				return nil, err
			}

			return p.WithHTTP(&http.Client{Transport: srv.Client().Transport}), nil
		},
		Client: func(u, tok, lib string) (*spoolbook.Client, error) {
			c, err := spoolbook.New(u, tok, lib)
			if err != nil {
				return nil, err
			}

			return c.WithHTTP(&http.Client{Transport: srv.Client().Transport}), nil
		},
		Wait: func(ctx context.Context, _ time.Duration) bool { return ctx.Err() == nil },
	}

	return h
}

func (h *harness) paired(t *testing.T) Paired {
	t.Helper()

	select {
	case p := <-h.connected:
		return p
	case <-time.After(5 * time.Second):
		t.Fatal("never paired")
		return Paired{}
	}
}

func TestBeginPollsUntilApprovedAndKeepsTheToken(t *testing.T) {
	h := newHarness(t, &fakeSpoolbook{approve: 3})
	ctx := context.Background()

	v, err := h.m.Begin(ctx, ctx)
	if err != nil {
		t.Fatal(err)
	}

	if v.State != Pending || v.UserCode != "BCDF-GHJK" || v.VerificationURI == "" {
		t.Fatalf("view %+v", v)
	}

	raw, _ := json.Marshal(v)
	if strings.Contains(string(raw), "secret-device") || strings.Contains(string(raw), "sbk_") {
		t.Fatalf("the view carries a secret: %s", raw)
	}

	p := h.paired(t)
	if p.Token != token || p.Library != library || p.LibraryName != "Shop" {
		t.Fatalf("paired %+v", p)
	}

	v, _ = h.m.View(ctx)
	if v.State != Linked || v.LibraryName != "Shop" {
		t.Fatalf("view after %+v", v)
	}

	raw, _ = json.Marshal(v)
	if strings.Contains(string(raw), "sbk_") {
		t.Fatalf("the view carries the token: %s", raw)
	}

	h.f.mu.Lock()
	defer h.f.mu.Unlock()

	if h.f.started[0]["name"] != ServerName || len(h.f.started[0]["install"]) != 32 {
		t.Fatalf("start body %+v", h.f.started[0])
	}

	for _, a := range h.f.authSeen {
		if a != "" {
			t.Fatalf("pairing sent a credential: %q", a)
		}
	}
}

func TestInstallIDIsKept(t *testing.T) {
	h := newHarness(t, &fakeSpoolbook{})
	ctx := context.Background()

	_, _ = h.m.Begin(ctx, ctx)
	_ = h.m.Cancel(ctx)
	_, _ = h.m.Begin(ctx, ctx)
	_ = h.m.Cancel(ctx)

	h.f.mu.Lock()
	defer h.f.mu.Unlock()

	if h.f.started[0]["install"] != h.f.started[1]["install"] {
		t.Fatal("the install id changed")
	}
}

func TestDeniedAndExpiredEndTheCode(t *testing.T) {
	for answer, want := range map[string]string{"access_denied": Denied, "expired_token": Expired} {
		t.Run(answer, func(t *testing.T) {
			h := newHarness(t, &fakeSpoolbook{answer: answer})
			ctx := context.Background()

			if _, err := h.m.Begin(ctx, ctx); err != nil {
				t.Fatal(err)
			}

			deadline := time.Now().Add(5 * time.Second)
			for {
				v, _ := h.m.View(ctx)
				if v.State == None && v.Ended == want {
					break
				}

				if time.Now().After(deadline) {
					t.Fatalf("view %+v", v)
				}

				time.Sleep(5 * time.Millisecond)
			}
		})
	}
}

func TestResumeConnectsAKeptPairing(t *testing.T) {
	h := newHarness(t, &fakeSpoolbook{})
	ctx := context.Background()

	_ = bridgekit.PutJSON(ctx, h.kv, pairedKey, Paired{URL: h.m.URL, Token: token, Library: library})

	if err := h.m.Resume(ctx); err != nil {
		t.Fatal(err)
	}

	if p := h.paired(t); p.Library != library {
		t.Fatalf("paired %+v", p)
	}
}

func TestSettingsWin(t *testing.T) {
	h := newHarness(t, &fakeSpoolbook{})
	h.m.FromSettings = true
	ctx := context.Background()

	if _, err := h.m.Begin(ctx, ctx); err != ErrSettings {
		t.Fatalf("begin: %v", err)
	}

	if err := h.m.Unpair(ctx, ctx); err != ErrSettings {
		t.Fatalf("unpair: %v", err)
	}

	if v, _ := h.m.View(ctx); v.State != Settings {
		t.Fatalf("view %+v", v)
	}
}

func TestUnpairStopsAndRevokesOnceSpoolbookAnswers(t *testing.T) {
	f := &fakeSpoolbook{}
	f.down.Store(true)
	h := newHarness(t, f)
	ctx := context.Background()

	_ = bridgekit.PutJSON(ctx, h.kv, pairedKey, Paired{URL: h.m.URL, Token: token, Library: library})

	// the revoke loop's wait returns only once spoolbook is back, so its
	// retry is the one that succeeds; a second wait is a failed retry
	waiting, back := make(chan struct{}), make(chan struct{})
	var waits atomic.Int32
	h.m.Wait = func(ctx context.Context, _ time.Duration) bool {
		if waits.Add(1) > 1 {
			t.Error("waited again after spoolbook was back")
			return false
		}

		close(waiting)
		<-back

		return ctx.Err() == nil
	}

	if err := h.m.Unpair(ctx, ctx); err != nil {
		t.Fatal(err)
	}

	if h.stopped.Load() != 1 {
		t.Fatal("sending didn't stop")
	}

	if p, _ := h.m.Load(ctx); p != nil {
		t.Fatal("the pairing is kept")
	}

	select { // spoolbook was down: it waits, then spoolbook is back
	case <-waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("never waited")
	}

	f.down.Store(false)
	close(back)

	deadline := time.Now().Add(5 * time.Second)
	for f.revokes.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("never revoked")
		}

		time.Sleep(5 * time.Millisecond)
	}

	for {
		if keys, err := h.kv.List(ctx, revokePrefix); err == nil && len(keys) == 0 {
			break
		}

		if time.Now().After(deadline) {
			t.Fatal("the revoke is still kept")
		}

		time.Sleep(5 * time.Millisecond)
	}

	if err := h.m.Unpair(ctx, ctx); err != ErrNotPaired {
		t.Fatalf("second unpair: %v", err)
	}
}

func TestBeginRefusesAVerificationAddressOffSpoolbook(t *testing.T) {
	h := newHarness(t, &fakeSpoolbook{foreign: true})
	ctx := context.Background()

	if _, err := h.m.Begin(ctx, ctx); err == nil {
		t.Fatal("a javascript: verification address was taken")
	}

	if v, _ := h.m.View(ctx); v.State != None {
		t.Fatalf("view %+v", v)
	}
}

func TestBeginRefusesWhilePaired(t *testing.T) {
	h := newHarness(t, &fakeSpoolbook{approve: 1})
	ctx := context.Background()

	if _, err := h.m.Begin(ctx, ctx); err != nil {
		t.Fatal(err)
	}

	h.paired(t)

	if _, err := h.m.Begin(ctx, ctx); !errors.Is(err, ErrPaired) {
		t.Fatalf("second begin: %v", err)
	}
}

func TestAPollForAReplacedCodeDoesNotPair(t *testing.T) {
	h := newHarness(t, &fakeSpoolbook{approve: 1})
	ctx := context.Background()

	var once sync.Once

	h.m.Wait = func(ctx context.Context, _ time.Duration) bool {
		// a newer code lands while this poll waits
		once.Do(func() {
			_ = bridgekit.PutJSON(ctx, h.kv, pendingKey, pending{DeviceCode: "newer", Expires: time.Now().Add(time.Minute)})
		})

		return ctx.Err() == nil
	}

	if _, err := h.m.Begin(ctx, ctx); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for h.f.revokes.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the stale poll's token was never deleted")
		}

		time.Sleep(5 * time.Millisecond)
	}

	select {
	case p := <-h.connected:
		t.Fatalf("a stale poll paired: %+v", p)
	default:
	}

	var pend pending
	if err := bridgekit.GetJSON(ctx, h.kv, pendingKey, &pend); err != nil || pend.DeviceCode != "newer" {
		t.Fatalf("the newer code is gone: %+v %v", pend, err)
	}
}
