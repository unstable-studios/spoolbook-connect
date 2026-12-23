package setup

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

const (
	token   = "sbk_0123456789abcdef_" + "abcdefghijABCDEFGHIJ0123456789_-abcdefghijk"
	library = "lib_0123456789abcdef"
	url     = "https://spoolbook.unstablestudios.com"
)

func TestClientSaysWhatToFix(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, url, token, library, want string
	}{
		{"nothing entered", url, "", "", NoTokenNoLibrary},
		{"blank", url, "  ", "\t", NoTokenNoLibrary},
		{"no token", url, "", library, NoToken},
		{"no library", url, token, "", NoLibrary},
		{"not a token", url, "abc", library, BadToken},
		{"not a library", url, token, "lib", BadLibrary},
		{"http", "http://spoolbook.example", token, library, BadURL},
		{"no address", "", token, library, BadURL},
		{"all set", url, token, library, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			client, why := Client(tc.url, tc.token, tc.library)
			if why != tc.want {
				t.Errorf("why = %q, want %q", why, tc.want)
			}

			if (client != nil) != (tc.want == "") {
				t.Errorf("client = %v with why %q", client, why)
			}

			if strings.Contains(why, token) {
				t.Error("the message carries the token")
			}
		})
	}
}

type checks struct {
	mu      sync.Mutex
	answers []error
	calls   int
}

func (c *checks) Self(context.Context) (spoolbook.Self, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	err := c.answers[min(c.calls, len(c.answers)-1)]
	c.calls++

	var self spoolbook.Self
	if err == nil {
		self.Library.ID, self.Library.Name = library, "Shop"
	}

	return self, err
}

type reports struct {
	mu   sync.Mutex
	seen []string
}

func (r *reports) report(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.seen = append(r.seen, s)
}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

var fast = Waits{Retry: time.Millisecond, RetryMax: time.Millisecond, Refused: time.Millisecond, RefusedMax: time.Millisecond}

func TestProbe(t *testing.T) {
	t.Parallel()

	unreachable := &spoolbook.Error{Class: spoolbook.Retry, Err: errors.New("dial tcp: refused")}

	for _, tc := range []struct {
		name    string
		answers []error
		want    bool
		seen    []string
	}{
		{"taken", []error{nil}, true, []string{""}},
		// a refusal is checked again, and clears once spoolbook takes it
		{"wrong token, then right", []error{&spoolbook.Error{Class: spoolbook.Pause, Status: 401}, nil}, true, []string{Refused, ""}},
		{"forbidden", []error{&spoolbook.Error{Class: spoolbook.Pause, Status: 403}, nil}, true, []string{Refused, ""}},
		{"moved", []error{&spoolbook.Error{Class: spoolbook.Pause, Status: 301, Location: "https://new.example/"}, nil},
			true, []string{"Spoolbook moved to https://new.example/. Enter that address as Spoolbook address in Settings.", ""}},
		{"not spoolbook", []error{&spoolbook.Error{Class: spoolbook.Permanent, Status: 404}, nil}, true, []string{NotSpoolbook, ""}},
		{"down, then up", []error{unreachable, unreachable, nil}, true, []string{Unreachable, Unreachable, ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			c := &checks{answers: tc.answers}
			r := &reports{}

			if got := Probe(context.Background(), c, r.report, nil, quiet, fast); got != tc.want {
				t.Errorf("Probe = %v, want %v", got, tc.want)
			}

			if strings.Join(r.seen, "|") != strings.Join(tc.seen, "|") {
				t.Errorf("reported %q, want %q", r.seen, tc.seen)
			}
		})
	}
}

func TestProbeStopsWithTheContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	c := &checks{answers: []error{&spoolbook.Error{Class: spoolbook.Retry, Err: errors.New("down")}}}

	done := make(chan bool)
	go func() { done <- Probe(ctx, c, func(string) {}, nil, quiet, DefaultWaits) }()

	cancel()

	select {
	case got := <-done:
		if got {
			t.Error("Probe reported the token taken")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Probe kept waiting after the context ended")
	}
}

// Against a stand-in for spoolbook's GET /api/libraries/:id/token: the
// right token and library are taken and say who they are, anything else is
// refused, and the check writes nothing.
func TestProbeAgainstSpoolbook(t *testing.T) {
	t.Parallel()

	var writes atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method != http.MethodGet {
			writes.Add(1)
		}

		if r.Header.Get("Authorization") != "Bearer "+token || r.URL.Path != "/api/libraries/"+library+"/token" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized","message":"That token can't write to this library. Create a new API token."}`))

			return
		}

		_, _ = w.Write([]byte(`{"library":{"id":"` + library + `","name":"Shop"},"token":{"id":"0123456789abcdef","name":"Connect"}}`))
	}))
	t.Cleanup(srv.Close)

	for _, tc := range []struct {
		name, token, library string
		want                 bool
	}{
		{"right", token, library, true},
		{"other token", "sbk_fedcba9876543210_" + strings.Repeat("x", 43), library, false},
		{"other library", token, "lib_fedcba9876543210", false},
	} {
		client, why := Client(srv.URL, tc.token, tc.library)
		if why != "" {
			t.Fatalf("%s: %s", tc.name, why)
		}

		r := &reports{}
		var named string
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		got := Probe(ctx, client.WithHTTP(srv.Client()), r.report, func(s spoolbook.Self) { named = s.Library.Name }, quiet, fast)
		cancel()

		if got != tc.want {
			t.Errorf("%s: Probe = %v, want %v (reported %q)", tc.name, got, tc.want, r.seen)
		}

		if tc.want && named != "Shop" {
			t.Errorf("%s: library named %q", tc.name, named)
		}

		if !tc.want && (len(r.seen) == 0 || r.seen[0] != Refused) {
			t.Errorf("%s: reported %q", tc.name, r.seen)
		}
	}

	if n := writes.Load(); n != 0 {
		t.Errorf("the check wrote %d times", n)
	}
}

// The token route's scope decides: one that can't list and add is told what
// to do, and a spoolbook that sends none is taken as before.
func TestProbeChecksTheScope(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, scope, want string
	}{
		{"from before scopes", "", ""},
		{"bridge", `,"scope":"bridge"`, ""},
		{"update", `,"scope":"update"`, TokenScope},
		{"station", `,"scope":"station"`, TokenScope},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"library":{"id":"` + library + `","name":"Shop"},"token":{"id":"0123456789abcdef","name":"Connect"` + tc.scope + `}}`))
			}))
			t.Cleanup(srv.Close)

			client, why := Client(srv.URL, token, library)
			if why != "" {
				t.Fatal(why)
			}

			r := &reports{}
			named := ""

			if !Probe(context.Background(), client.WithHTTP(srv.Client()), r.report, func(s spoolbook.Self) { named = s.Library.Name }, quiet, fast) {
				t.Fatal("the token wasn't taken")
			}

			if len(r.seen) != 1 || r.seen[0] != tc.want {
				t.Errorf("reported %q, want %q", r.seen, tc.want)
			}

			if named != "Shop" {
				t.Errorf("library named %q", named)
			}
		})
	}
}

// The page words this one itself, so the two must say the same.
func TestTokenScopeMatchesThePage(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile("../../ui/src/locales/en.json")
	if err != nil {
		t.Fatal(err)
	}

	var en map[string]string
	if err := json.Unmarshal(raw, &en); err != nil {
		t.Fatal(err)
	}

	if got := en["spoolbook.errors.tokenScope"]; got != TokenScope {
		t.Errorf("en.json says %q, want %q", got, TokenScope)
	}
}
