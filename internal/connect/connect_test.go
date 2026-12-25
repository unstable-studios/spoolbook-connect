package connect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/busapi"
	"github.com/prusa3d/prusa-connect/sdk/event"
	"github.com/prusa3d/prusa-connect/sdk/routesapi"
	"github.com/prusa3d/prusa-connect/sdk/stateapi"

	"github.com/unstable-studios/spoolbook-connect/internal/bridge"
	"github.com/unstable-studios/spoolbook-connect/internal/setup"
	"github.com/unstable-studios/spoolbook-connect/pkg/bridgekit"
	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type call struct {
	device string
	kind   string
	any    any
}

type recorder struct {
	calls   []call
	fail    error
	resyncs int
	// resyncedAfter is how many events were handled before the last resync
	resyncedAfter int
}

func (r *recorder) Resync(context.Context) error {
	r.resyncs++
	r.resyncedAfter = len(r.calls)
	return errors.New("materials down")
}

func (r *recorder) OnSpool(_ context.Context, ev bridge.SpoolEvent, at time.Time) error {
	r.calls = append(r.calls, call{at.UTC().Format(time.RFC3339), "spool", ev})
	return r.fail
}

func (r *recorder) OnTool(_ context.Context, ev bridge.ToolEvent, at time.Time) error {
	r.calls = append(r.calls, call{at.UTC().Format(time.RFC3339), "tool", ev})
	return r.fail
}

func (r *recorder) OnJobStarted(_ context.Context, d string, ev bridge.JobStarted) error {
	r.calls = append(r.calls, call{d, "started", ev})
	return r.fail
}

func (r *recorder) OnJobSettled(_ context.Context, d string, ev bridge.JobSettled) error {
	r.calls = append(r.calls, call{d, "settled", ev})
	return r.fail
}

func envelope(t *testing.T, id, typ, subject string, data any) json.RawMessage {
	t.Helper()

	raw, _ := json.Marshal(data)
	env, err := json.Marshal(event.Envelope{
		SpecVersion: "1.0", ID: id, Type: typ, Subject: subject, Class: event.ClassState,
		Source: "urn:prusa:site:local/" + strings.Replace(subject, ":", "/", 1), Data: raw,
	})
	if err != nil {
		t.Fatal(err)
	}

	return env
}

func TestDispatcherRoutesEachType(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	kv := bridgekit.NewMemKV()
	d := &Dispatcher{Handler: rec, KV: kv, Log: quiet}

	w := busapi.Window{Cursor: "c1", Events: []json.RawMessage{
		envelope(t, "1", event.TypeDeviceJobStarted, "device:p1", event.JobStarted{JobID: "j1", DisplayName: "Benchy"}),
		timed(t, envelope(t, "2", TypeMaterialsSpool, "sink:materials", map[string]any{"spool_id": 4, "remaining_weight_g": 812.5}),
			time.Date(2026, 12, 6, 20, 0, 0, 0, time.UTC)),
		envelope(t, "3", event.TypeDeviceJobSettled, "device:p1", event.JobSettled{JobID: "j1", Outcome: event.JobFinished}),
		envelope(t, "4", TypeMaterialsTool, "sink:materials", map[string]any{}),
		envelope(t, "5", event.TypeDeviceJobStarted, "dashboard:everyone", event.JobStarted{JobID: "j2"}),
		json.RawMessage(`not json`),
		timed(t, envelope(t, "6", TypeMaterialsTool, "sink:materials", map[string]any{
			"device_id": "p1", "tool_id": "1", "material_uuid": "m", "spool_id": 4,
		}), time.Date(2026, 12, 6, 21, 0, 0, 0, time.UTC)),
	}}

	if err := d.Window(context.Background(), w); err != nil {
		t.Fatal(err)
	}

	if len(rec.calls) != 4 {
		t.Fatalf("calls = %+v", rec.calls)
	}

	if c := rec.calls[0]; c.kind != "started" || c.device != "p1" || c.any.(bridge.JobStarted).DisplayName != "Benchy" {
		t.Errorf("started = %+v", c)
	}

	if c := rec.calls[1]; c.kind != "spool" || c.device != "2026-12-06T20:00:00Z" || c.any.(bridge.SpoolEvent).SpoolID != 4 || c.any.(bridge.SpoolEvent).Remaining != 812.5 {
		t.Errorf("spool = %+v", c)
	}

	if c := rec.calls[2]; c.kind != "settled" || c.device != "p1" || c.any.(bridge.JobSettled).Outcome != bridge.Finished {
		t.Errorf("settled = %+v", c)
	}

	if c := rec.calls[3]; c.kind != "tool" || c.device != "2026-12-06T21:00:00Z" ||
		c.any.(bridge.ToolEvent).DeviceID != "p1" || c.any.(bridge.ToolEvent).ToolID != "1" || *c.any.(bridge.ToolEvent).SpoolID != 4 {
		t.Errorf("tool = %+v", c)
	}

	if cursor(d) != "c1" {
		t.Errorf("cursor not kept")
	}
}

// timed sets an envelope's time.
func timed(t *testing.T, raw json.RawMessage, at time.Time) json.RawMessage {
	t.Helper()

	var env event.Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatal(err)
	}

	env.Time = at

	out, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}

	return out
}

// An event is tried again by the time that passed, not by how often: Connect
// answers at once while Materials is down.
func TestDispatcherRetriesThenSkips(t *testing.T) {
	t.Parallel()

	down := errors.New("materials down")
	for name, tc := range map[string]struct {
		age   time.Duration
		err   error
		tried time.Duration
	}{
		"just happened":         {0, down, RetryFor},
		"4 minutes ago":         {4 * time.Minute, down, RetryFor - 4*time.Minute},
		"from before a restart": {3 * time.Hour, down, RetryAtLeast},
		"a clock ahead":         {-time.Hour, down, RetryFor},
		"no time":               {0, down, RetryFor},
		"refused":               {0, fmt.Errorf("materials: %w", errRefused), RefusedFor},
		"a full store":          {0, fmt.Errorf("put: %w", stateapi.ErrNamespaceFull), RetryBriefly},
		"a broken record":       {0, fmt.Errorf("get: %w", bridgekit.ErrUnreadable), 0},
		"a record too large":    {0, fmt.Errorf("put: %w", stateapi.ErrValueTooLarge), 0},
		"a key it refuses":      {0, fmt.Errorf("put: %w", stateapi.ErrKey), 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var logged strings.Builder
				rec := &recorder{fail: tc.err}
				d := &Dispatcher{Handler: rec, KV: bridgekit.NewMemKV(), Log: slog.New(slog.NewTextHandler(&logged, nil))}
				start := time.Now()
				at := start.Add(-tc.age)
				if name == "no time" {
					at = time.Time{}
				}

				if err := d.Window(t.Context(), busapi.Window{Cursor: "c2", Events: []json.RawMessage{started(t, "p1", "j1", at)}}); err != nil {
					t.Fatal(err)
				}

				if tried := time.Since(start); tried != tc.tried {
					t.Errorf("tried for %v", tried)
				}

				if cursor(d) != "c2" {
					t.Error("cursor not kept after skipping")
				}

				for _, want := range []string{"device:p1", "j1", "Benchy", "skipped"} {
					if !strings.Contains(logged.String(), want) {
						t.Errorf("%q isn't in the log: %s", want, logged.String())
					}
				}
			})
		})
	}
}

// started is a printer's start event.
func started(t *testing.T, device, job string, at time.Time) json.RawMessage {
	t.Helper()

	return timed(t, envelope(t, device+job, event.TypeDeviceJobStarted, "device:"+device, event.JobStarted{JobID: job, DisplayName: "Benchy", Started: at}), at)
}

// flaky fails the events it has an error for, by type.
type flaky struct {
	recorder
	fails map[string]error
	tried map[string]int
}

func (f *flaky) try(kind string) error {
	f.tried[kind]++
	return f.fails[kind]
}

func (f *flaky) OnJobStarted(_ context.Context, _ string, ev bridge.JobStarted) error {
	f.tried[ev.JobID]++
	return f.try("start")
}

func (f *flaky) OnJobSettled(context.Context, string, bridge.JobSettled) error {
	return f.try("settle")
}

func (f *flaky) OnSpool(context.Context, bridge.SpoolEvent, time.Time) error { return f.try("spool") }

func newFlaky() (*flaky, *Dispatcher) {
	f := &flaky{fails: map[string]error{}, tried: map[string]int{}}
	return f, &Dispatcher{Handler: f, KV: bridgekit.NewMemKV(), Log: quiet}
}

// 8 printers start and end a print while Materials is down. The outage is
// waited for once: after that, each start has a short try. What works runs
// once, and what was skipped stays skipped.
func TestOneOutageIsWaitedForOnce(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		err   error
		tried time.Duration
	}{
		"down":    {errors.New("materials down"), RetryFor + 7*RetryBriefly},
		"refused": {errRefused, RefusedFor + 7*RetryBriefly},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f, d := newFlaky()
				f.fails["start"] = tc.err
				begun := time.Now()

				w := busapi.Window{Cursor: "c1"}
				for i := range 8 {
					p := fmt.Sprint("p", i)
					w.Events = append(w.Events, started(t, p, "j"+p, begun),
						envelope(t, "s"+p, event.TypeDeviceJobSettled, "device:"+p, event.JobSettled{JobID: "j" + p}))
				}

				if err := d.Window(t.Context(), w); err != nil {
					t.Fatal(err)
				}

				if took := time.Since(begun); took != tc.tried {
					t.Errorf("the stream waited %v", took)
				}

				// tried at 0, 1, 3 and 5 s
				if f.tried["settle"] != 8 || f.tried["jp7"] != 4 {
					t.Errorf("tried %v", f.tried)
				}
			})
		})
	}
}

// Only a sign that what was down is back ends an outage. The next one is waited
// for again.
func TestOutageEnds(t *testing.T) {
	t.Parallel()

	settle := func(t *testing.T, _ time.Time) json.RawMessage {
		return envelope(t, "s", event.TypeDeviceJobSettled, "device:p1", event.JobSettled{JobID: "j1"})
	}
	spool := func(t *testing.T, at time.Time) json.RawMessage {
		return timed(t, envelope(t, "m", TypeMaterialsSpool, "sink:materials", map[string]any{"spool_id": 1}), at)
	}

	for name, tc := range map[string]struct {
		event func(t *testing.T, now time.Time) json.RawMessage
		tried time.Duration
	}{
		"a start works":                 {func(t *testing.T, now time.Time) json.RawMessage { return started(t, "p2", "ok", now) }, RetryFor},
		"Materials sends an event":      {spool, RetryFor},
		"one it sent before the outage": {func(t *testing.T, now time.Time) json.RawMessage { return spool(t, now.Add(-time.Hour)) }, RetryBriefly},
		"a settle needs no Materials":   {settle, RetryBriefly},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f, d := newFlaky()
				window := func(raw json.RawMessage) time.Duration {
					start := time.Now()
					if err := d.Window(t.Context(), busapi.Window{Events: []json.RawMessage{raw}}); err != nil {
						t.Fatal(err)
					}

					return time.Since(start)
				}

				down := errors.New("materials down")
				f.fails["start"] = down
				window(started(t, "p1", "j1", time.Now()))
				time.Sleep(time.Second)

				f.fails["start"] = nil
				window(tc.event(t, time.Now()))

				f.fails["start"] = down
				if tried := window(started(t, "p1", "j2", time.Now())); tried != tc.tried {
					t.Errorf("the next start was tried for %v", tried)
				}
			})
		})
	}
}

// One broken record or a full store says nothing of the next event.
func TestBrokenRecordIsNoOutage(t *testing.T) {
	t.Parallel()

	for _, broken := range []error{bridgekit.ErrUnreadable, stateapi.ErrNamespaceFull} {
		synctest.Test(t, func(t *testing.T) {
			f, d := newFlaky()
			f.fails["settle"], f.fails["start"] = broken, errors.New("materials down")
			begun := time.Now()
			_ = d.Window(t.Context(), busapi.Window{Events: []json.RawMessage{
				envelope(t, "s", event.TypeDeviceJobSettled, "device:p1", event.JobSettled{JobID: "j1"}),
				started(t, "p1", "j2", begun.Add(RetryFor)),
			}})

			if waited := time.Since(begun); waited < RetryFor {
				t.Errorf("%v: the start after it was tried for %v", broken, waited)
			}
		})
	}
}

// The module stops while an event fails: at once, and the window is read again.
func TestDispatcherKeepsAnEventWhenStopped(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d := &Dispatcher{Handler: &recorder{fail: errors.New("down")}, KV: bridgekit.NewMemKV(), Log: quiet}
		ctx, stop := context.WithCancel(t.Context())
		time.AfterFunc(90*time.Second, stop)
		begun := time.Now()

		err := d.Window(ctx, busapi.Window{Cursor: "c2", Events: []json.RawMessage{started(t, "p1", "j1", begun)}})
		if !errors.Is(err, context.Canceled) || cursor(d) != "" || time.Since(begun) != 90*time.Second {
			t.Errorf("ended with %v after %v, cursor %q", err, time.Since(begun), cursor(d))
		}
	})
}

// Down is worth another try, a no isn't.
func TestMaterialsRefusals(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		caller  Caller
		refused bool
	}{
		"not running":        {callError{routesapi.ErrCallUnavailable}, false},
		"not declared":       {callError{routesapi.ErrCallNotDeclared}, true},
		"denied":             {callError{routesapi.ErrCallDenied}, true},
		"invalid":            {callError{routesapi.ErrCallInvalid}, true},
		"answers 403":        {&fakeCaller{status: 403}, true},
		"answers 408":        {&fakeCaller{status: 408}, false},
		"answers 429":        {&fakeCaller{status: 429}, false},
		"answers 500":        {&fakeCaller{status: 500}, false},
		"connection is lost": {callError{io.EOF}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if _, err := (Materials{Caller: tc.caller}).Tools(t.Context(), "p1"); err == nil || errors.Is(err, errRefused) != tc.refused {
				t.Errorf("%v", err)
			}
		})
	}
}

// callError fails every call.
type callError struct{ err error }

func (c callError) Call(context.Context, routesapi.CallParams) (routesapi.Response, error) {
	return routesapi.Response{}, fmt.Errorf("routes.call: %w", c.err)
}

// fakeCaller answers Materials' routes from fixed pages.
type fakeCaller struct {
	tools  [][]bridge.Tool
	spools [][]bridge.MaterialsSpool
	seen   []routesapi.CallParams
	status int
	// raw, when set, is the answer to every call.
	raw string
}

func (f *fakeCaller) Call(_ context.Context, p routesapi.CallParams) (routesapi.Response, error) {
	f.seen = append(f.seen, p)
	if f.status != 0 {
		return routesapi.Response{Status: f.status, Body: []byte(`{"code":"materials/x"}`)}, nil
	}

	if f.raw != "" {
		return routesapi.Response{Status: 200, Body: []byte(f.raw)}, nil
	}

	q, _ := url.ParseQuery(p.Query)
	offset, _ := strconv.Atoi(q.Get("offset"))
	n := offset / pageLimit

	var body any
	switch p.Path {
	case "/printers/tools":
		page := map[string]any{"tools": f.tools[n], "total": 1}
		if n+1 < len(f.tools) {
			page["next"] = offset + pageLimit
		}
		body = page
	case "/spools":
		page := map[string]any{"spools": f.spools[n], "total": 1}
		if n+1 < len(f.spools) {
			page["next"] = offset + pageLimit
		}
		body = page
	}

	raw, _ := json.Marshal(body)

	return routesapi.Response{Status: 200, Body: raw}, nil
}

func ptr(n int64) *int64 { return &n }

func TestMaterialsToolsWalksPagesAndFiltersThePrinter(t *testing.T) {
	t.Parallel()

	f := &fakeCaller{tools: [][]bridge.Tool{
		{{DeviceID: "p0", ToolID: "0"}, {DeviceID: "p1", ToolID: "0", SpoolID: ptr(3), Remaining: 500}},
		{{DeviceID: "p1", ToolID: "1", SpoolID: ptr(4), Remaining: 200}},
	}}
	m := Materials{Caller: f}

	tools, err := m.Tools(context.Background(), "p1")
	if err != nil {
		t.Fatal(err)
	}

	if len(tools) != 2 || *tools[0].SpoolID != 3 || tools[1].ToolID != "1" {
		t.Fatalf("tools = %+v", tools)
	}

	if f.seen[0].Module != MaterialsNamespace || f.seen[0].Method != http.MethodGet || f.seen[0].Principal != "" {
		t.Errorf("call = %+v", f.seen[0])
	}
}

func TestMaterialsSpoolFindsByID(t *testing.T) {
	t.Parallel()

	f := &fakeCaller{spools: [][]bridge.MaterialsSpool{{{ID: 1}}, {{ID: 2, Remaining: 640}}}}
	m := Materials{Caller: f}.As("user:operator")

	s, err := m.Spool(context.Background(), 2)
	if err != nil || s.Remaining != 640 {
		t.Fatalf("spool = %+v, %v", s, err)
	}

	if _, err := m.Spool(context.Background(), 9); !errors.Is(err, bridgekit.ErrNotFound) {
		t.Errorf("missing spool: %v", err)
	}

	if f.seen[0].Principal != "user:operator" {
		t.Errorf("principal = %q", f.seen[0].Principal)
	}
}

func TestMaterialsRefusalIsAnError(t *testing.T) {
	t.Parallel()

	m := Materials{Caller: &fakeCaller{status: 503}}
	if _, err := m.Tools(context.Background(), "p1"); err == nil {
		t.Fatal("a 503 was taken as an answer")
	}
}

type listSpools []bridge.MaterialsSpool

func (l listSpools) Spools(context.Context, string) ([]bridge.MaterialsSpool, error) { return l, nil }

func newRoutes() (*Routes, http.Handler) {
	kv := bridgekit.NewMemKV()
	b := bridge.New(kv, nil, quiet, time.Now)
	rt := &Routes{
		Links: b.Links, Outbox: b.Outbox, Jobs: b.Jobs, KV: kv,
		Spools: listSpools{{ID: 1, UUID: "u1", BrandName: "Prusament", MaterialName: "PLA Galaxy Black", ColorRGBA: "#000000ff", Remaining: 812}, {ID: 2, UUID: "u2"}},
	}

	rt.SetHost("spoolbook.example")

	return rt, rt.Handler()
}

func do(h http.Handler, method, target, ctype, body string) *httptest.ResponseRecorder {
	return doAs(h, "user:operator", method, target, ctype, body)
}

// doAs makes a request the way the host hands one over: through
// routesapi.Request, with the principal it authorized.
func doAs(h http.Handler, principal, method, target, ctype, body string) *httptest.ResponseRecorder {
	path, query, _ := strings.Cut(target, "?")
	in := routesapi.Request{Method: method, Path: path, Query: query, Body: []byte(body), Principal: principal}
	if ctype != "" {
		in.Headers = map[string][]string{"Content-Type": {ctype}}
	}

	req, err := in.HTTP(context.Background())
	if err != nil {
		panic(err)
	}

	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	return w
}

func TestLinkRoutes(t *testing.T) {
	t.Parallel()

	_, h := newRoutes()

	var tok struct{ Token string }
	_ = json.Unmarshal(do(h, http.MethodGet, "/token", "", "").Body.Bytes(), &tok)
	if !regexp.MustCompile(`^1\.[0-9a-f]{64}$`).MatchString(tok.Token) {
		t.Fatalf("token = %q", tok.Token)
	}

	q := "?token=" + tok.Token
	jsonType := "application/json"

	cases := []struct {
		method, target, ctype, body string
		status                      int
	}{
		{http.MethodPut, "/links/1" + q, jsonType, `{"brand":"prusament","filament":"pla-galaxy-black","spool":"a1"}`, 200},
		{http.MethodPut, "/links/0" + q, jsonType, `{"brand":"v","filament":"f","spool":"s"}`, 400},
		{http.MethodPut, "/links/2" + q, jsonType, `{"brand":"v","filament":"../f","spool":"s"}`, 400},
		{http.MethodPut, "/links/2" + q, jsonType, `nope`, 400},
		{http.MethodDelete, "/links/2" + q, "", ``, 404},
		{http.MethodGet, "/links", "", ``, 200},
		// what another site could send: a form, or no token
		{http.MethodPut, "/links/3" + q, "application/x-www-form-urlencoded", `{"brand":"v","filament":"f","spool":"s"}`, 415},
		{http.MethodPut, "/links/3" + q, "text/plain", `{"brand":"v","filament":"f","spool":"s"}`, 415},
		{http.MethodPut, "/links/3", jsonType, `{"brand":"v","filament":"f","spool":"s"}`, 403},
		{http.MethodPut, "/links/3?token=00", jsonType, `{"brand":"v","filament":"f","spool":"s"}`, 403},
		{http.MethodDelete, "/links/1", "", ``, 403},
	}

	for _, tc := range cases {
		w := do(h, tc.method, tc.target, tc.ctype, tc.body)
		if w.Code != tc.status {
			t.Errorf("%s %s (%s) = %d %s, want %d", tc.method, tc.target, tc.ctype, w.Code, w.Body, tc.status)
		}
	}

	var list struct{ Links []bridgekit.Link }
	_ = json.Unmarshal(do(h, http.MethodGet, "/links", "", "").Body.Bytes(), &list)
	if len(list.Links) != 1 || list.Links[0].Spool != (spoolbook.Spool{Brand: "prusament", Filament: "pla-galaxy-black", Spool: "a1"}) {
		t.Fatalf("links = %+v", list.Links)
	}

	var spools struct{ Spools []SpoolRow }
	_ = json.Unmarshal(do(h, http.MethodGet, "/spools", "", "").Body.Bytes(), &spools)
	if len(spools.Spools) != 2 || spools.Spools[0].Link == nil || spools.Spools[1].Link != nil {
		t.Fatalf("spools = %+v", spools.Spools)
	}

	if w := do(h, http.MethodDelete, "/links/1"+q, "", ""); w.Code != http.StatusNoContent {
		t.Errorf("delete = %d", w.Code)
	}

	if w := do(h, http.MethodGet, "/status", "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"spoolbook":"spoolbook.example"`) {
		t.Errorf("status = %d %s", w.Code, w.Body)
	}
}

func TestTokenIsPerPerson(t *testing.T) {
	t.Parallel()

	rt, _ := newRoutes()
	ctx := context.Background()
	a, _ := rt.formToken(ctx, "user:a")
	b, _ := rt.formToken(ctx, "user:b")
	if a == b || a == "" {
		t.Errorf("tokens %q %q", a, b)
	}
}

// fakeLibrary answers Library from a fixed library, counting the reads.
type fakeLibrary struct {
	mu    sync.Mutex
	lib   spoolbook.Library
	err   error
	reads []int
}

func (f *fakeLibrary) Library(_ context.Context, since int) (spoolbook.Library, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.reads = append(f.reads, since)
	if f.err != nil {
		return spoolbook.Library{}, f.err
	}

	if since == f.lib.Revision {
		return spoolbook.Library{Revision: since, Unchanged: true}, nil
	}

	return f.lib, nil
}

func (f *fakeLibrary) SpoolPage(s spoolbook.Spool) string {
	return "https://spoolbook.example/app/spool/" + s.String()
}

func grams(g float64) *float64 { return &g }

func testLibraryOf() spoolbook.Library {
	return spoolbook.Library{
		Revision: 3,
		Filaments: []spoolbook.LibraryFilament{{
			ID: "prusament/pla", Brand: "Prusament", Name: "PLA", Material: "PLA",
			Colors: []spoolbook.LibraryColor{{ID: "galaxy-black", Name: "Galaxy Black", Swatch: []string{"#3D3E3D"}}},
			Spools: []spoolbook.LibrarySpool{
				{ID: "s2", Color: "galaxy-black", Remaining: grams(120)},
				{ID: "s1", Color: "galaxy-black", Remaining: grams(640), Tag: "0b6a5c1e-0000-4000-8000-000000000001"},
			},
		}},
		Moved: []spoolbook.Move{{From: "prusament/pla-old/s1", To: "prusament/pla/s1"}},
	}
}

func TestLibraryRoute(t *testing.T) {
	t.Parallel()

	rt, h := newRoutes()
	now := time.Now()
	rt.Now = func() time.Time { return now }

	// no settings yet: what to set up, not an error
	rt.SetSetup("Enter a library token and the library ID in Settings. Nothing is sent until then.")
	w := do(h, http.MethodGet, "/library", "", "")
	// Connect's SDK reads the code only from a whole problem document.
	if ct := w.Header().Get("Content-Type"); ct != "application/problem+json" || !strings.Contains(w.Body.String(), `"status":409`) {
		t.Errorf("not a problem document: %s %s", ct, w.Body.String())
	}
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "spoolbook-connect/not-set-up") || !strings.Contains(w.Body.String(), "Enter a library token") {
		t.Fatalf("not set up = %d %s", w.Code, w.Body)
	}

	rt.SetSetup("")
	if w := do(h, http.MethodGet, "/library", "", ""); w.Code != http.StatusConflict {
		t.Errorf("no reader = %d", w.Code)
	}

	// spoolbook down: says so, and the token isn't in it
	down := &fakeLibrary{err: &spoolbook.Error{Class: spoolbook.Retry, Err: errors.New("dial tcp: refused")}}
	rt.SetLibrary(down)
	if w := do(h, http.MethodGet, "/library", "", ""); w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "spoolbook-connect/spoolbook") {
		t.Errorf("down = %d %s", w.Code, w.Body)
	}

	f := &fakeLibrary{lib: testLibraryOf()}
	rt.SetLibrary(f)

	var got LibraryAnswer
	w = do(h, http.MethodGet, "/library", "", "")
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if w.Code != 200 || got.Revision != 3 || len(got.Rows) != 2 || got.Rows[0].Path != "prusament/pla/s1" ||
		got.Rows[0].Brand != "prusament" || got.Rows[0].Filament != "pla" || got.Rows[0].Color != "Galaxy Black" ||
		got.Rows[0].Swatch[0] != "#3D3E3D" || *got.Rows[0].Remaining != 640 {
		t.Fatalf("library = %d %+v", w.Code, got)
	}

	// read once a minute; then again with the revision, and unchanged keeps the rows
	do(h, http.MethodGet, "/library", "", "")
	now = now.Add(LibraryFresh + time.Second)
	got = LibraryAnswer{}
	_ = json.Unmarshal(do(h, http.MethodGet, "/library", "", "").Body.Bytes(), &got)
	if fmt.Sprint(f.reads) != "[0 3]" || len(got.Rows) != 2 {
		t.Errorf("reads = %v, rows = %d", f.reads, len(got.Rows))
	}
}

func TestLibraryWhenSpoolbookGoesDown(t *testing.T) {
	t.Parallel()

	rt, h := newRoutes()
	now := time.Now()
	rt.Now = func() time.Time { return now }

	f := &fakeLibrary{lib: testLibraryOf()}
	rt.SetLibrary(f)
	do(h, http.MethodGet, "/library", "", "")

	// down after a read: the library it had, marked stale
	f.mu.Lock()
	f.err = &spoolbook.Error{Class: spoolbook.Retry, Err: errors.New("dial tcp: refused")}
	f.mu.Unlock()
	now = now.Add(LibraryFresh + time.Second)

	var got LibraryAnswer
	w := do(h, http.MethodGet, "/library", "", "")
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if w.Code != 200 || !got.Stale || len(got.Rows) != 2 {
		t.Fatalf("down after a read = %d %s", w.Code, w.Body)
	}

	// not asked again until LibraryRetry is up
	do(h, http.MethodGet, "/library", "", "")
	now = now.Add(LibraryRetry + time.Second)
	do(h, http.MethodGet, "/library", "", "")
	if len(f.reads) != 3 {
		t.Errorf("reads while down = %v", f.reads)
	}

	// back: fresh again
	f.mu.Lock()
	f.err = nil
	f.mu.Unlock()
	now = now.Add(LibraryRetry + time.Second)
	got = LibraryAnswer{}
	_ = json.Unmarshal(do(h, http.MethodGet, "/library", "", "").Body.Bytes(), &got)
	if got.Stale || len(got.Rows) != 2 {
		t.Errorf("back up = %+v", got)
	}
}

func TestLibraryWhileTheTokenCheckCantReachSpoolbook(t *testing.T) {
	t.Parallel()

	rt, h := newRoutes()
	rt.SetSetup(setup.Unreachable)
	rt.SetLibrary(&fakeLibrary{err: &spoolbook.Error{Class: spoolbook.Retry, Err: errors.New("down")}})

	// spoolbook down isn't a setting to fix
	if w := do(h, http.MethodGet, "/library", "", ""); w.Code != http.StatusBadGateway {
		t.Errorf("unreachable = %d %s", w.Code, w.Body)
	}
}

// slowLibrary answers once release is closed, counting the reads.
type slowLibrary struct {
	release chan struct{}
	mu      sync.Mutex
	reads   int
}

func (*slowLibrary) SpoolPage(spoolbook.Spool) string { return "" }

func (s *slowLibrary) Library(context.Context, int) (spoolbook.Library, error) {
	s.mu.Lock()
	s.reads++
	s.mu.Unlock()
	<-s.release

	return testLibraryOf(), nil
}

func TestLibraryReadsOnceForManyAndDoesntHoldStatus(t *testing.T) {
	t.Parallel()

	rt, h := newRoutes()
	slow := &slowLibrary{release: make(chan struct{})}
	rt.SetLibrary(slow)

	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if w := do(h, http.MethodGet, "/library", "", ""); w.Code != 200 {
				t.Errorf("library = %d", w.Code)
			}
		}()
	}

	// status answers while the library read is out
	done := make(chan struct{})
	go func() {
		do(h, http.MethodGet, "/status", "", "")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Error("status waited on the library read")
	}

	close(slow.release)
	wg.Wait()
	if slow.reads != 1 {
		t.Errorf("reads = %d, want 1", slow.reads)
	}
}

func TestLibraryRowsOfABigLibrary(t *testing.T) {
	t.Parallel()

	lib := testLibraryOf()
	for i := range 500 {
		lib.Filaments[0].Spools = append(lib.Filaments[0].Spools, spoolbook.LibrarySpool{ID: fmt.Sprintf("x%03d", i)})
	}

	// a filament id spoolbook wouldn't send is left out, not a crash
	lib.Filaments = append(lib.Filaments, spoolbook.LibraryFilament{ID: "nobrand", Spools: []spoolbook.LibrarySpool{{ID: "s"}}})

	rows := LibraryRows(lib)
	if len(rows) != 502 || rows[len(rows)-1].Path != "prusament/pla/x499" {
		t.Errorf("rows = %d, last %+v", len(rows), rows[len(rows)-1])
	}
}

func TestSpoolsSayWhereALinkMoved(t *testing.T) {
	t.Parallel()

	rt, h := newRoutes()
	rt.SetLibrary(&fakeLibrary{lib: testLibraryOf()})
	do(h, http.MethodGet, "/library", "", "")

	ctx := context.Background()
	_ = rt.Links.Put(ctx, bridgekit.Link{OutsideSpool: 1, Spool: spoolbook.Spool{Brand: "prusament", Filament: "pla-old", Spool: "s1"}})

	var got struct {
		Spools []SpoolRow `json:"spools"`
	}
	_ = json.Unmarshal(do(h, http.MethodGet, "/spools", "", "").Body.Bytes(), &got)
	if len(got.Spools) == 0 || got.Spools[0].LinkMovedTo != "prusament/pla/s1" {
		t.Errorf("spools = %+v", got.Spools)
	}
}

func TestStatusNamesTheLibrary(t *testing.T) {
	t.Parallel()

	rt, h := newRoutes()

	var st Status
	_ = json.Unmarshal(do(h, http.MethodGet, "/status", "", "").Body.Bytes(), &st)
	if st.Library != nil {
		t.Errorf("library before the check = %+v", st.Library)
	}

	var self spoolbook.Self
	self.Library.ID, self.Library.Name = "lib_0123456789abcdef", "Shop"
	rt.SetLibraryName(self)

	_ = json.Unmarshal(do(h, http.MethodGet, "/status", "", "").Body.Bytes(), &st)
	if st.Library == nil || st.Library.Name != "Shop" {
		t.Errorf("library = %+v", st.Library)
	}
}

func cursor(d *Dispatcher) string {
	c, _ := d.Cursor(context.Background())
	return c
}

func TestStatusShowsAPause(t *testing.T) {
	t.Parallel()

	rt, h := newRoutes()
	ctx := context.Background()
	_ = rt.Outbox.Remaining(ctx, spoolbook.Spool{Brand: "v", Filament: "f", Spool: "s"}, 1, time.Time{}, 0)
	_, _ = rt.Outbox.Flush(ctx, refuser{})

	var st Status
	_ = json.Unmarshal(do(h, http.MethodGet, "/status", "", "").Body.Bytes(), &st)
	if st.Paused == nil || st.Paused.Status != 401 || len(st.Pending) != 1 {
		t.Fatalf("status = %+v", st)
	}

	// nothing left waiting and the wait over: no notice
	_ = rt.Links.Put(ctx, bridgekit.Link{OutsideSpool: 1, Spool: spoolbook.Spool{Brand: "v", Filament: "f", Spool: "s"}})
	pending, _ := rt.Outbox.Pending(ctx)
	_ = rt.KV.Delete(ctx, pending[0].Key)
	rt.Outbox = bridgekit.NewOutbox(rt.KV, quiet, func() time.Time { return time.Now().Add(7 * time.Hour) })
	st = Status{}
	_ = json.Unmarshal(do(rt.Handler(), http.MethodGet, "/status", "", "").Body.Bytes(), &st)
	if st.Paused != nil {
		t.Errorf("paused = %+v", st.Paused)
	}
}

type refuser struct{}

func (refuser) Send(context.Context, spoolbook.Spool, spoolbook.Update) (spoolbook.Result, error) {
	return spoolbook.Result{}, &spoolbook.Error{Class: spoolbook.Pause, Status: 401, Code: "unauthorized"}
}

func TestSignedOutCantWrite(t *testing.T) {
	t.Parallel()

	_, h := newRoutes()
	tok := do(h, http.MethodGet, "/token", "", "")

	for _, w := range []*httptest.ResponseRecorder{
		doAs(h, "", http.MethodGet, "/token", "", ""),
		doAs(h, "", http.MethodPut, "/links/1?token=x", "application/json", `{"brand":"v","filament":"f","spool":"s"}`),
		doAs(h, "", http.MethodDelete, "/links/1?token=x", "", ""),
	} {
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "Sign in to Connect") {
			t.Errorf("signed out = %d %s", w.Code, w.Body)
		}
	}

	if tok.Header().Get("Cache-Control") != "no-store" || tok.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("token headers = %v", tok.Header())
	}
}

func TestFormKeyRotates(t *testing.T) {
	t.Parallel()

	rt, _ := newRoutes()
	ctx := context.Background()
	now := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	rt.Now = func() time.Time { return now }

	old, _ := rt.formToken(ctx, "user:a")
	if !strings.HasPrefix(old, "1.") {
		t.Fatalf("token = %q", old)
	}

	// 30 days on: a new key, and the old token still works for a day
	now = now.Add(KeyLife)
	fresh, _ := rt.formToken(ctx, "user:a")
	if !strings.HasPrefix(fresh, "2.") || fresh == old {
		t.Fatalf("token after rotation = %q", fresh)
	}

	for _, tc := range []struct {
		token string
		after time.Duration
		ok    bool
	}{
		{fresh, 0, true},
		{old, 0, true},
		{old, KeyGrace - time.Minute, true},
		{old, KeyGrace, false},
		{fresh, KeyGrace, true},
		{"2.00", 0, false},
	} {
		at := now
		rt.Now = func() time.Time { return at.Add(tc.after) }
		if ok, _ := rt.tokenOK(ctx, "user:a", tc.token); ok != tc.ok {
			t.Errorf("token %.6s… after %v: %v, want %v", tc.token, tc.after, ok, tc.ok)
		}
	}

	// another person's token is not this one's
	rt.Now = func() time.Time { return now }
	if ok, _ := rt.tokenOK(ctx, "user:b", fresh); ok {
		t.Error("user:b accepted user:a's token")
	}

	// the keys survive a restart
	again := &Routes{KV: rt.KV, Now: rt.Now}
	if ok, _ := again.tokenOK(ctx, "user:a", fresh); !ok {
		t.Error("the key didn't survive a restart")
	}
}

func TestDispatcherResyncsAfterAGap(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	d := &Dispatcher{Handler: rec, KV: bridgekit.NewMemKV(), Log: quiet}

	// after the window's events; a failed resync doesn't hold the window
	w := busapi.Window{Cursor: "c1", Resync: true, Events: []json.RawMessage{
		envelope(t, "1", TypeMaterialsSpool, "sink:materials", map[string]any{"spool_id": 4}),
	}}
	if err := d.Window(context.Background(), w); err != nil {
		t.Fatal(err)
	}

	if rec.resyncs != 1 || cursor(d) != "c1" || len(rec.calls) != 1 || rec.resyncedAfter != 1 {
		t.Errorf("resyncs = %d after %d events, cursor %q", rec.resyncs, rec.resyncedAfter, cursor(d))
	}

	_ = d.Window(context.Background(), busapi.Window{Cursor: "c2"})
	if rec.resyncs != 1 {
		t.Errorf("resynced without a gap")
	}
}

func TestDispatcherTakesANullSpool(t *testing.T) {
	t.Parallel()

	rec := &recorder{}
	d := &Dispatcher{Handler: rec, KV: bridgekit.NewMemKV(), Log: quiet}
	w := busapi.Window{Events: []json.RawMessage{
		envelope(t, "1", TypeMaterialsTool, "sink:materials", map[string]any{"device_id": "p1", "tool_id": "0", "spool_id": nil}),
	}}

	if err := d.Window(context.Background(), w); err != nil {
		t.Fatal(err)
	}

	if len(rec.calls) != 1 || rec.calls[0].any.(bridge.ToolEvent).SpoolID != nil {
		t.Errorf("calls = %+v", rec.calls)
	}
}

func TestLinkChangesRunRelinked(t *testing.T) {
	t.Parallel()

	rt, h := newRoutes()

	type change struct {
		id     int64
		before string
	}

	var got []change
	rt.Relinked = func(_ context.Context, id int64, before *bridgekit.Link) error {
		c := change{id: id}
		if before != nil {
			c.before = before.Spool.Spool
		}

		got = append(got, c)

		return errors.New("spoolbook down")
	}

	var tok struct{ Token string }
	_ = json.Unmarshal(do(h, http.MethodGet, "/token", "", "").Body.Bytes(), &tok)
	q := "?token=" + tok.Token

	for _, step := range []struct {
		method, body string
		status       int
	}{
		{http.MethodPut, `{"brand":"prusament","filament":"pla","spool":"a1"}`, 200},
		{http.MethodPut, `{"brand":"prusament","filament":"pla","spool":"a2"}`, 200},
		{http.MethodDelete, ``, 204},
		{http.MethodDelete, ``, 404},
	} {
		ctype := ""
		if step.body != "" {
			ctype = "application/json"
		}

		if w := do(h, step.method, "/links/1"+q, ctype, step.body); w.Code != step.status {
			t.Fatalf("%s %s = %d %s", step.method, step.body, w.Code, w.Body)
		}
	}

	want := []change{{1, ""}, {1, "a1"}, {1, "a2"}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Errorf("relinked = %+v", got)
	}
}

func TestPutLinkAsksForBrandOfABodyFromBeforeTheRename(t *testing.T) {
	t.Parallel()

	_, h := newRoutes()
	var tok struct{ Token string }

	_ = json.Unmarshal(do(h, http.MethodGet, "/token", "", "").Body.Bytes(), &tok)

	w := do(h, http.MethodPut, "/links/1?token="+tok.Token, "application/json", `{"vendor":"prusament","filament":"pla","spool":"a1"}`)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "Send brand, filament and spool.") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

func TestStatusSaysWhyItIsConverting(t *testing.T) {
	t.Parallel()

	rt, h := newRoutes()
	rt.SetConverting("store down")

	var st Status
	_ = json.Unmarshal(do(h, http.MethodGet, "/status", "", "").Body.Bytes(), &st)

	if st.Converting != "store down" {
		t.Errorf("status = %+v", st)
	}
}

// A module with no token yet has no host, and its status says what
// to enter.
func TestStatusSaysWhatToSetUp(t *testing.T) {
	t.Parallel()

	kv := bridgekit.NewMemKV()
	b := bridge.New(kv, nil, quiet, time.Now)
	rt := &Routes{Links: b.Links, Outbox: b.Outbox, Jobs: b.Jobs, KV: kv, Spools: listSpools{}}
	h := rt.Handler()

	const why = "Enter a library token and the library ID in Settings. Nothing is sent until then."
	rt.SetSetup(why)

	var st Status
	_ = json.Unmarshal(do(h, http.MethodGet, "/status", "", "").Body.Bytes(), &st)

	if st.Setup != why || st.Spoolbook != "" {
		t.Errorf("status = %+v", st)
	}

	rt.SetSetup("")
	if w := do(h, http.MethodGet, "/status", "", ""); strings.Contains(w.Body.String(), `"setup"`) {
		t.Errorf("status = %s", w.Body.String())
	}
}
