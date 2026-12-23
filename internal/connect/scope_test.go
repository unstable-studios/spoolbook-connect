package connect

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/unstable-studios/spoolbook-connect/internal/setup"
	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

// scopeRefusal is spoolbook's answer to a list or create the token's scope
// doesn't allow.
var scopeRefusal = &spoolbook.Error{Class: spoolbook.Pause, Status: http.StatusForbidden, Code: "insufficient_scope"}

type refusesCreate struct{}

func (refusesCreate) Create(context.Context, []spoolbook.CreateSpool) (spoolbook.CreateResult, error) {
	return spoolbook.CreateResult{}, scopeRefusal
}

func wantScope(t *testing.T, what string, code int, body string) {
	t.Helper()

	var p problem
	_ = json.Unmarshal([]byte(body), &p)

	if code != http.StatusConflict || p.Code != "spoolbook-connect/token-scope" || p.Title != setup.TokenScope {
		t.Errorf("%s = %d %s", what, code, body)
	}
}

func TestRoutesSayTheTokenCantList(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		setup string
		err   error
	}{
		{"known from the check", setup.TokenScope, nil},
		{"refused by the list", "", scopeRefusal},
	} {
		rt, h, q := planRoutes(t)
		rt.SetSetup(tc.setup)

		if tc.err != nil {
			rt.SetLibrary(&fakeLibrary{err: tc.err})
		}

		for _, path := range []string{"/library", "/plan"} {
			w := do(h, http.MethodGet, path, "", "")
			wantScope(t, tc.name+" "+path, w.Code, w.Body.String())
		}

		w := do(h, http.MethodPost, "/plan/apply"+q, "application/json", "{}")
		wantScope(t, tc.name+" apply", w.Code, w.Body.String())

		if tc.err != nil {
			w = do(h, http.MethodPost, "/spools/1/create"+q, "application/json", "{}")
			wantScope(t, tc.name+" create", w.Code, w.Body.String())
		}
	}
}

func TestCreateSaysTheTokenCantAdd(t *testing.T) {
	t.Parallel()

	rt, h, q := planRoutes(t)
	rt.Twins.Materials.(*stockOnly).stock[0].UUID = "u-1"
	rt.Twins.Use(refusesCreate{})

	w := do(h, http.MethodPost, "/spools/1/create"+q, "application/json", "{}")
	wantScope(t, "create", w.Code, w.Body.String())
}

// A library read before the refusal doesn't stand in for it.
func TestAnOlderReadDoesNotHideTheScopeRefusal(t *testing.T) {
	t.Parallel()

	rt, h := newRoutes()
	now := time.Now()
	rt.Now = func() time.Time { return now }

	f := &fakeLibrary{lib: testLibraryOf()}
	rt.SetLibrary(f)

	if w := do(h, http.MethodGet, "/library", "", ""); w.Code != http.StatusOK {
		t.Fatalf("first read = %d", w.Code)
	}

	f.mu.Lock()
	f.err = scopeRefusal
	f.mu.Unlock()

	now = now.Add(LibraryFresh)

	// asked again, and from what's kept until the retry
	for range 2 {
		w := do(h, http.MethodGet, "/library", "", "")
		wantScope(t, "after the refusal", w.Code, w.Body.String())
	}
}

func TestStatusNamesTheScopeProblem(t *testing.T) {
	t.Parallel()

	rt, h, _ := planRoutes(t)
	rt.SetSetup(setup.TokenScope)

	var st Status
	_ = json.Unmarshal(do(h, http.MethodGet, "/status", "", "").Body.Bytes(), &st)

	if st.Setup != setup.TokenScope || st.SetupCode != "token-scope" {
		t.Errorf("status = %+v", st)
	}

	rt.SetSetup(setup.Refused)

	if w := do(h, http.MethodGet, "/status", "", ""); strings.Contains(w.Body.String(), "setup_code") {
		t.Errorf("status = %s", w.Body)
	}
}
