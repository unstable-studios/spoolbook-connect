package spoolbook

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	testToken   = "sbk_0123456789abcdef_" + "abcdefghijABCDEFGHIJ0123456789_-abcdefghijk"
	testLibrary = "lib_0123456789abcdef"
)

func newTestClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()

	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	c, err := New(srv.URL, testToken, testLibrary)
	if err != nil {
		// httptest serves on 127.0.0.1 over http, which ParseBaseURL allows.
		t.Fatal(err)
	}

	return c.WithHTTP(srv.Client())
}

func TestSendWritesTheRequestSpoolbookExpects(t *testing.T) {
	t.Parallel()

	var got struct {
		method, path, auth, ctype string
		body                      map[string]any
	}

	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		got.method, got.path = r.Method, r.URL.Path
		got.auth, got.ctype = r.Header.Get("Authorization"), r.Header.Get("Content-Type")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &got.body)
		w.Header().Set("Date", "Thu, 19 Nov 2026 21:30:01 GMT")
		_, _ = w.Write([]byte(`{"spool":{"id":"s1","remaining":470,"remaining_at":"2026-11-19T21:30:00.5Z",` +
			`"prints":[{"print":"ab","date":"2026-11-19","grams":5},{"print":"ab","tool":1,"repeat":2,"date":"2026-11-19","at":"2026-11-19T20:59:00.000Z","grams":12.3}]},` +
			`"revision":7,"changed":true}`))
	})

	remaining := 480.5
	tool := 1
	res, err := c.Send(context.Background(), Spool{"prusament", "pla-galaxy-black", "s1"}, Update{
		Remaining: &remaining,
		Print:     &Print{Print: strings.Repeat("a", 64), Tool: &tool, Date: "2026-11-19", Grams: 12.3, File: "benchy.bgcode", At: "2026-11-19T20:59:00.000Z"},
		At:        Stamp(time.Date(2026, 11, 19, 22, 0, 0, 0, time.FixedZone("CET", 3600))),
	})
	if err != nil {
		t.Fatal(err)
	}

	if !res.Date.Equal(time.Date(2026, 11, 19, 21, 30, 1, 0, time.UTC)) {
		t.Errorf("date = %v", res.Date)
	}

	if res.Revision != 7 || !res.Changed || res.Spool.Remaining == nil || *res.Spool.Remaining != 470 ||
		res.Spool.RemainingAt != "2026-11-19T21:30:00.5Z" ||
		!slices.Equal(res.Spool.Prints, []CountedPrint{{Print: "ab"}, {Print: "ab", Tool: 1, Repeat: 2, At: "2026-11-19T20:59:00.000Z"}}) {
		t.Errorf("result = %+v", res)
	}

	if got.method != http.MethodPost || got.path != "/api/libraries/"+testLibrary+"/spools/prusament/pla-galaxy-black/s1" {
		t.Errorf("request = %s %s", got.method, got.path)
	}

	if got.auth != "Bearer "+testToken || got.ctype != "application/json" {
		t.Errorf("headers: auth=%q type=%q", got.auth, got.ctype)
	}

	if got.body["remaining"] != 480.5 {
		t.Errorf("remaining = %v", got.body["remaining"])
	}

	if got.body["at"] != "2026-11-19T21:00:00.000Z" {
		t.Errorf("at = %v", got.body["at"])
	}

	p, _ := got.body["print"].(map[string]any)
	if p["grams"] != 12.3 || p["tool"] != 1.0 || p["file"] != "benchy.bgcode" || p["date"] != "2026-11-19" || p["at"] != "2026-11-19T20:59:00.000Z" {
		t.Errorf("print = %v", p)
	}

	if _, has := p["again"]; has {
		t.Errorf("again sent when false")
	}
}

func TestSendWritesOnlyWhatIsSet(t *testing.T) {
	t.Parallel()

	var bodies []string

	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(raw))
		_, _ = w.Write([]byte(`{"spool":{},"revision":1,"changed":true}`))
	})

	at := Stamp(time.Date(2026, 12, 6, 22, 0, 0, 0, time.FixedZone("CET", 3600)))
	spool := Spool{"prusament", "pla", "s1"}

	if _, err := c.Send(context.Background(), spool, Update{Loaded: &Loaded{Printer: "xl", Name: "XL", Tool: 0, At: at}}); err != nil {
		t.Fatal(err)
	}

	if _, err := c.Send(context.Background(), spool, Update{Unloaded: &Unloaded{Printer: "xl", Tool: 0, At: at}}); err != nil {
		t.Fatal(err)
	}

	// an amount and print with no time: spoolbook refuses an empty one
	remaining := 480.5
	if _, err := c.Send(context.Background(), spool, Update{Remaining: &remaining, Print: &Print{Print: "a"}}); err != nil {
		t.Fatal(err)
	}

	want := []string{
		`{"loaded":{"printer":"xl","name":"XL","tool":0,"at":"2026-12-06T21:00:00.000Z"}}`,
		`{"unloaded":{"printer":"xl","tool":0,"at":"2026-12-06T21:00:00.000Z"}}`,
		`{"remaining":480.5,"print":{"print":"a","grams":0}}`,
	}
	if !slices.Equal(bodies, want) {
		t.Errorf("bodies = %q", bodies)
	}
}

// A spool with years of prints answers all of them.
func TestSendReadsALongHistory(t *testing.T) {
	t.Parallel()

	prints := strings.Repeat(`{"print":"`+strings.Repeat("a", 64)+`","grams":12.3,"at":"2026-11-19T20:59:00.000Z"},`, 2000)
	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"spool":{"prints":[` + strings.TrimSuffix(prints, ",") + `],"remaining":470},"revision":7,"changed":true}`))
	})

	remaining := 470.0
	res, err := c.Send(context.Background(), Spool{"prusament", "pla", "s1"}, Update{Remaining: &remaining})
	if err != nil || res.Spool.Remaining == nil || *res.Spool.Remaining != 470 {
		t.Fatalf("%+v, %v", res, err)
	}
}

func TestSendClassifiesFailures(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		status     int
		header     map[string]string
		body       string
		class      Class
		code       string
		retryAfter time.Duration
	}{
		{"rate limited", 429, map[string]string{"Retry-After": "60"}, `{"error":"rate_limited","message":"Too many"}`, Retry, "rate_limited", time.Minute},
		{"server error", 500, nil, `oops`, Retry, "", 0},
		{"bad gateway", 502, nil, ``, Retry, "", 0},
		{"conflict", 409, nil, `{"error":"conflict"}`, Retry, "conflict", 0},
		{"library invalid", 409, nil, `{"error":"library_invalid"}`, Retry, "library_invalid", 0},
		{"bad token", 401, nil, `{"error":"unauthorized"}`, Pause, "unauthorized", 0},
		{"forbidden", 403, nil, `{"error":"forbidden"}`, Pause, "forbidden", 0},
		{"no spool", 404, nil, `{"error":"not_found"}`, Missing, "not_found", 0},
		{"too large", 413, nil, `{"error":"too_large"}`, Permanent, "too_large", 0},
		{"invalid", 422, nil, `{"error":"invalid"}`, Permanent, "invalid", 0},
		{"bad request", 400, nil, `{"error":"bad_request"}`, Permanent, "bad_request", 0},
		{"redirect", 302, map[string]string{"Location": "https://elsewhere.example/"}, ``, Pause, "", 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
				for k, v := range tc.header {
					w.Header().Set(k, v)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})

			remaining := 1.0
			_, err := c.Send(context.Background(), Spool{"v", "f", "s"}, Update{Remaining: &remaining})

			var failure *Error
			if !errors.As(err, &failure) {
				t.Fatalf("err = %v, want *Error", err)
			}

			if failure.Class != tc.class || failure.Status != tc.status || failure.Code != tc.code || failure.RetryAfter != tc.retryAfter {
				t.Errorf("got class=%v status=%d code=%q retryAfter=%v", failure.Class, failure.Status, failure.Code, failure.RetryAfter)
			}

			if strings.Contains(err.Error(), testToken) {
				t.Errorf("error quotes the token: %v", err)
			}
		})
	}
}

func TestSendDoesNotFollowRedirects(t *testing.T) {
	t.Parallel()

	reached := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	t.Cleanup(other.Close)

	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	})

	remaining := 1.0
	if _, err := c.Send(context.Background(), Spool{"v", "f", "s"}, Update{Remaining: &remaining}); err == nil {
		t.Fatal("a redirect succeeded")
	}

	if reached {
		t.Error("the redirect was followed, with the token")
	}
}

func TestSendNetworkErrorRetries(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	addr := srv.URL
	srv.Close()

	c, err := New(addr, testToken, testLibrary)
	if err != nil {
		t.Fatal(err)
	}

	remaining := 1.0
	_, err = c.Send(context.Background(), Spool{"v", "f", "s"}, Update{Remaining: &remaining})

	var failure *Error
	if !errors.As(err, &failure) || failure.Class != Retry || failure.Status != 0 {
		t.Fatalf("err = %#v", err)
	}
}

func TestSendRefusesBadSpoolIDsBeforeSending(t *testing.T) {
	t.Parallel()

	c := newTestClient(t, func(http.ResponseWriter, *http.Request) { t.Error("sent") })

	remaining := 1.0
	_, err := c.Send(context.Background(), Spool{"v", "../x", "s"}, Update{Remaining: &remaining})

	var failure *Error
	if !errors.As(err, &failure) || failure.Class != Permanent {
		t.Fatalf("err = %v", err)
	}
}

func TestNewChecksSettings(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name, url, token, library string
		ok                        bool
	}{
		{"default", "https://spoolbook.unstablestudios.com", testToken, testLibrary, true},
		{"trailing slash", "https://spoolbook.unstablestudios.com/", testToken, testLibrary, true},
		{"localhost http", "http://localhost:8787", testToken, testLibrary, true},
		{"plain http", "http://spoolbook.example", testToken, testLibrary, false},
		{"no host", "https://", testToken, testLibrary, false},
		{"credentials in url", "https://u:p@spoolbook.example", testToken, testLibrary, false},
		{"bad token", "https://spoolbook.example", "sbk_nope", testLibrary, false},
		{"bad library", "https://spoolbook.example", testToken, "short", false},
	}

	for _, tc := range cases {
		_, err := New(tc.url, tc.token, tc.library)
		if (err == nil) != tc.ok {
			t.Errorf("%s: err = %v", tc.name, err)
		}

		if err != nil && strings.Contains(err.Error(), testToken) {
			t.Errorf("%s: error quotes the token", tc.name)
		}
	}
}

func TestParseRetryAfter(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	cases := map[string]time.Duration{
		"":                              0,
		"60":                            time.Minute,
		"junk":                          0,
		"Thu, 19 Nov 2026 12:02:00 GMT": 2 * time.Minute,
		"Thu, 19 Nov 2026 11:00:00 GMT": 0,
		"86400":                         time.Hour,
		"Fri, 20 Nov 2026 12:00:00 GMT": time.Hour,
	}

	for in, want := range cases {
		if got := parseRetryAfter(in, now); got != want {
			t.Errorf("parseRetryAfter(%q) = %v, want %v", in, got, want)
		}
	}
}

// Check writes nothing, and reads spoolbook's answer to a body of null: its
// 400 bad_request means the token got past the check; 401, 403 or a redirect
// is refused; 5xx, 429 or the network is try again; anything else isn't
// spoolbook.
func TestSelf(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		status int
		body   string
		class  Class
		ok     bool
	}{
		{http.StatusOK, `{"library":{"id":"` + testLibrary + `","name":"Shop"},"token":{"id":"0123456789abcdef","name":"Connect"}}`, 0, true},
		{http.StatusOK, `ok`, Permanent, false},
		{http.StatusOK, `{}`, Permanent, false},
		{http.StatusNotFound, `{"error":"not_found"}`, Permanent, false},
		{http.StatusMethodNotAllowed, ``, Permanent, false},
		{http.StatusUnauthorized, `{"error":"unauthorized"}`, Pause, false},
		{http.StatusForbidden, `{"error":"forbidden"}`, Pause, false},
		{http.StatusMovedPermanently, ``, Pause, false},
		{http.StatusServiceUnavailable, ``, Retry, false},
		{http.StatusTooManyRequests, `{"error":"rate_limited"}`, Retry, false},
	} {
		var method, path, auth string

		c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			method, path, auth = r.Method, r.URL.Path, r.Header.Get("Authorization")

			switch tc.status {
			case http.StatusMovedPermanently:
				w.Header().Set("Location", "https://new.example/")
			case http.StatusTooManyRequests:
				w.Header().Set("Retry-After", "120")
			}

			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		})

		self, err := c.Self(context.Background())
		if method != http.MethodGet || path != "/api/libraries/"+testLibrary+"/token" || auth != "Bearer "+testToken {
			t.Errorf("%d: %s %s with %q", tc.status, method, path, auth)
		}

		if tc.ok {
			if err != nil || self.Library.Name != "Shop" || self.Token.Name != "Connect" {
				t.Errorf("%d: %+v, %v", tc.status, self, err)
			}

			continue
		}

		var failure *Error
		if !errors.As(err, &failure) || failure.Class != tc.class || failure.Status != tc.status {
			t.Errorf("%d %s: err = %#v", tc.status, tc.body, err)

			continue
		}

		if strings.Contains(err.Error(), testToken) {
			t.Errorf("%d: the token is in the error", tc.status)
		}

		if tc.status == http.StatusMovedPermanently && failure.Location != "https://new.example/" {
			t.Errorf("location = %q", failure.Location)
		}

		if tc.status == http.StatusTooManyRequests && failure.RetryAfter != 2*time.Minute {
			t.Errorf("retry after = %v", failure.RetryAfter)
		}
	}
}

func TestSelfNetworkErrorRetries(t *testing.T) {
	t.Parallel()

	c, err := New("http://127.0.0.1:1", testToken, testLibrary)
	if err != nil {
		t.Fatal(err)
	}

	var failure *Error
	if _, err := c.Self(context.Background()); !errors.As(err, &failure) || failure.Class != Retry {
		t.Errorf("err = %v", err)
	}
}

func TestLibrary(t *testing.T) {
	t.Parallel()

	var query string

	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		if r.URL.Path != "/api/libraries/"+testLibrary+"/spools" {
			w.WriteHeader(http.StatusNotFound)
			return
		}

		if r.URL.Query().Get("since") == "7" {
			_, _ = w.Write([]byte(`{"revision":7,"unchanged":true}`))
			return
		}

		_, _ = w.Write([]byte(`{"revision":7,"filaments":[{"id":"prusament/pla","brand":"Prusament","name":"PLA","material":"PLA",
			"colors":[{"id":"galaxy-black","name":"Galaxy Black","swatch":["#3D3E3D"],"sizes":[{"id":"1kg","net_weight":1000,"codes":["8594173675124"]}]}],
			"spools":[{"id":"s1","color":"galaxy-black","size":"1kg","remaining":640.5,"net_weight":1000}]}],
			"moved":[{"from":"prusament/pla-old/s1","to":"prusament/pla/s1"}]}`))
	})

	lib, err := c.Library(context.Background(), 0)
	if err != nil || query != "" {
		t.Fatalf("Library(0) = %v, query %q", err, query)
	}

	f := lib.Filaments[0]
	if lib.Revision != 7 || f.ID != "prusament/pla" || f.Colors[0].Sizes[0].Codes[0] != "8594173675124" ||
		*f.Spools[0].Remaining != 640.5 || lib.Moved[0].To != "prusament/pla/s1" {
		t.Errorf("Library(0) = %+v", lib)
	}

	lib, err = c.Library(context.Background(), 7)
	if err != nil || query != "since=7" || !lib.Unchanged || lib.Filaments != nil {
		t.Errorf("Library(7) = %+v, %v, query %q", lib, err, query)
	}
}

func TestCreate(t *testing.T) {
	t.Parallel()

	var got struct {
		Spools []CreateSpool `json:"spools"`
	}

	var auth, method, kind string

	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		auth, method, kind = r.Header.Get("Authorization"), r.Method, r.Header.Get("Content-Type")
		if r.URL.Path != "/api/libraries/"+testLibrary+"/spools" {
			w.WriteHeader(http.StatusNotFound)
			return
		}

		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"revision":9,"spools":[{"key":"materials/1","path":"prusament/pla/s9","created":true},
			{"key":"materials/2","error":{"code":"no-color","title":"No such color"}}]}`))
	})

	left := 640.5
	res, err := c.Create(context.Background(), []CreateSpool{
		{Key: "materials/1", Target: CreateTarget{Color: "prusament/pla", Variant: "galaxy-black"}, Remaining: &left},
		{Key: "materials/2", Target: CreateTarget{OPT: "opt-1"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	if method != http.MethodPost || kind != "application/json" || !strings.HasPrefix(auth, "Bearer ") {
		t.Fatalf("method %s content type %q auth %q", method, kind, auth)
	}

	if len(got.Spools) != 2 || got.Spools[0].Target.Variant != "galaxy-black" || *got.Spools[0].Remaining != 640.5 || got.Spools[1].Target.OPT != "opt-1" {
		t.Fatalf("sent %+v", got.Spools)
	}

	if res.Revision != 9 || res.Spools[0].Path != "prusament/pla/s9" || !res.Spools[0].Created || res.Spools[1].Error.Code != "no-color" {
		t.Fatalf("answer %+v", res)
	}
}

func TestCreateRefusesAnEmptyOrOversizeBatch(t *testing.T) {
	t.Parallel()

	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) { t.Error("sent a request") })

	for _, n := range []int{0, MaxCreate + 1} {
		var e *Error
		if _, err := c.Create(context.Background(), make([]CreateSpool, n)); !errors.As(err, &e) || e.Class != Permanent {
			t.Fatalf("%d spools: %v", n, err)
		}
	}
}

func TestCreateRefusedTokenPauses(t *testing.T) {
	t.Parallel()

	c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) })

	var e *Error
	if _, err := c.Create(context.Background(), []CreateSpool{{Key: "k"}}); !errors.As(err, &e) || e.Class != Pause {
		t.Fatalf("err %v", err)
	}
}

func TestSpoolPage(t *testing.T) {
	t.Parallel()

	c, err := New("https://spoolbook.example/base", testToken, testLibrary)
	if err != nil {
		t.Fatal(err)
	}

	got := c.SpoolPage(Spool{Brand: "prusament", Filament: "pla", Spool: "s1"})
	if got != "https://spoolbook.example/base/app/spool/prusament/pla/s1?library="+testLibrary {
		t.Errorf("page = %s", got)
	}
}
