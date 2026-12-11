package connect

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/unstable-studios/spoolbook-connect/internal/match"
	"github.com/unstable-studios/spoolbook-connect/internal/twins"
	"github.com/unstable-studios/spoolbook-connect/pkg/bridgekit"
	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

// stockOnly is a Materials with fixed stock that makes spools as asked.
type stockOnly struct{ stock []twins.MSpool }

func (s *stockOnly) Stock(context.Context) ([]twins.MSpool, error) { return s.stock, nil }
func (s *stockOnly) Add(_ context.Context, d twins.Draft) (int64, error) {
	id := int64(500 + len(s.stock))
	s.stock = append(s.stock, twins.MSpool{Spool: match.Spool{ID: id}, Notes: d.Notes})

	return id, nil
}
func (s *stockOnly) Patch(context.Context, int64, twins.Patch) error      { return nil }
func (s *stockOnly) Custom(context.Context, twins.Custom) (string, error) { return "custom", nil }
func (s *stockOnly) Merge(context.Context, int64, int64) error            { return nil }

func planRoutes(t *testing.T) (*Routes, http.Handler, string) {
	t.Helper()

	rt, h := newRoutes()
	rt.Twins = &twins.Runner{KV: rt.KV, Links: rt.Links, Materials: &stockOnly{stock: []twins.MSpool{
		{Spool: match.Spool{ID: 1, Brand: "Prusament", Type: "PLA", ColorRGBA: "#1b1b1fff", Remaining: 300}},
	}}}

	rt.SetLibrary(&fakeLibrary{lib: spoolbook.Library{Revision: 3, Filaments: []spoolbook.LibraryFilament{{
		ID: "prusament/pla", Brand: "Prusament", Name: "PLA", Material: "PLA",
		Colors: []spoolbook.LibraryColor{{ID: "galaxy-black", Name: "Galaxy Black", Swatch: []string{"#1b1b1f"}}},
		Spools: []spoolbook.LibrarySpool{{ID: "a", Color: "galaxy-black", Remaining: grams(320)}, {ID: "b", Color: "galaxy-black", Remaining: grams(1000)}},
	}}}})

	var tok struct{ Token string }
	_ = json.Unmarshal(do(h, http.MethodGet, "/token", "", "").Body.Bytes(), &tok)

	return rt, h, "?token=" + tok.Token
}

func TestPlanRoute(t *testing.T) {
	t.Parallel()

	_, h, _ := planRoutes(t)

	w := do(h, http.MethodGet, "/plan", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}

	var a PlanAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil {
		t.Fatal(err)
	}

	if !a.Review || a.Counts["link"] != 1 || a.Counts["add_to_materials"] != 1 || len(a.Colors) != 1 ||
		a.Colors[0].Key != "prusament/pla/galaxy-black" || a.Job != nil {
		t.Fatalf("answer %+v", a)
	}
}

func TestPlanRouteNeedsALibrary(t *testing.T) {
	t.Parallel()

	rt, h := newRoutes()
	rt.Twins = &twins.Runner{KV: rt.KV, Links: rt.Links, Materials: &stockOnly{}}

	if w := do(h, http.MethodGet, "/plan", "", ""); w.Code != http.StatusConflict {
		t.Fatalf("status %d", w.Code)
	}
}

func TestPlanWritesAreGuarded(t *testing.T) {
	t.Parallel()

	_, h, _ := planRoutes(t)

	for _, path := range []string{"/plan/apply", "/plan/dismiss"} {
		if w := do(h, http.MethodPost, path, "application/json", "{}"); w.Code != http.StatusForbidden {
			t.Fatalf("%s without the token: %d", path, w.Code)
		}
	}

	if w := do(h, http.MethodPut, "/plan/picks", "application/json", "{}"); w.Code != http.StatusForbidden {
		t.Fatalf("picks without the token: %d", w.Code)
	}
}

func TestPicksDismissAndApply(t *testing.T) {
	t.Parallel()

	rt, h, q := planRoutes(t)
	j := "application/json"

	w := do(h, http.MethodPut, "/plan/picks"+q, j, `{"skip":["s/prusament/pla/b"]}`)

	var a PlanAnswer
	_ = json.Unmarshal(w.Body.Bytes(), &a)

	if w.Code != http.StatusOK || a.Counts["add_to_materials"] != 0 || len(a.Picks.Skip) != 1 {
		t.Fatalf("picks: %d %+v", w.Code, a)
	}

	if w := do(h, http.MethodPost, "/plan/dismiss"+q, j, "{}"); w.Code != http.StatusNoContent {
		t.Fatalf("dismiss: %d", w.Code)
	}

	if s, _ := rt.Twins.State(context.Background()); !s.Dismissed || !s.Started.IsZero() {
		t.Fatalf("Review later started twins: %+v", s)
	}

	if w := do(h, http.MethodPost, "/plan/apply"+q, j, "{}"); w.Code != http.StatusAccepted {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		var ja JobAnswer
		_ = json.Unmarshal(do(h, http.MethodGet, "/plan/job", "", "").Body.Bytes(), &ja)

		if ja.Job != nil && ja.Job.State == twins.JobDone {
			if ja.Job.Report.Done != 1 {
				t.Fatalf("job %+v", ja.Job)
			}

			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("job didn't finish: %+v", ja.Job)
		}

		time.Sleep(10 * time.Millisecond)
	}

	if l, err := rt.Links.Get(context.Background(), 1); err != nil || l.Spool.String() != "prusament/pla/a" {
		t.Fatalf("link %+v %v", l, err)
	}

	var after PlanAnswer
	_ = json.Unmarshal(do(h, http.MethodGet, "/plan", "", "").Body.Bytes(), &after)

	if after.Review || after.Dismissed || after.Plan.Linked != 1 {
		t.Fatalf("after apply %+v", after)
	}
}

// makes is a spoolbook that adds every spool, or refuses with a title.
type makes struct {
	sent   []spoolbook.CreateSpool
	refuse string
}

func (m *makes) Create(_ context.Context, spools []spoolbook.CreateSpool) (spoolbook.CreateResult, error) {
	m.sent = append(m.sent, spools...)

	var res spoolbook.CreateResult
	for _, c := range spools {
		made := spoolbook.Created{Key: c.Key, Created: true, Path: "prusament/pla/new"}
		if m.refuse != "" {
			made = spoolbook.Created{Key: c.Key, Error: &struct {
				Code  string `json:"code"`
				Title string `json:"title"`
			}{"invalid", m.refuse}}
		}

		res.Spools = append(res.Spools, made)
	}

	return res, nil
}

func TestCreateSpoolRoute(t *testing.T) {
	t.Parallel()

	rt, h, q := planRoutes(t)
	j := "application/json"
	rt.Twins.Materials.(*stockOnly).stock[0].UUID = "u-1"
	sb := &makes{refuse: "Can't add a gradient yet"}
	rt.Twins.Use(sb)

	relinked := 0
	count := func(context.Context, int64, *bridgekit.Link) error { relinked++; return nil }
	rt.Twins.Relinked, rt.Relinked = count, count

	if w := do(h, http.MethodPost, "/spools/1/create", j, "{}"); w.Code != http.StatusForbidden {
		t.Fatalf("without the token: %d", w.Code)
	}

	w := do(h, http.MethodPost, "/spools/1/create"+q, j, "{}")
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "Can't add a gradient yet.") {
		t.Fatalf("refused: %d %s", w.Code, w.Body)
	}

	sb.refuse = ""
	w = do(h, http.MethodPost, "/spools/1/create"+q, j, "{}")

	var link bridgekit.Link
	_ = json.Unmarshal(w.Body.Bytes(), &link)

	if w.Code != http.StatusOK || link.OutsideSpool != 1 || link.Spool.String() != "prusament/pla/new" {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}

	// the color the plan matched, as a sync would send it
	if got := sb.sent[len(sb.sent)-1].Target; got.Color != "prusament/pla" || got.Variant != "galaxy-black" {
		t.Fatalf("target %+v", got)
	}

	// the printer's tool marks move once, as for a link made by hand
	if relinked != 1 {
		t.Fatalf("relinked %d times", relinked)
	}

	if w := do(h, http.MethodPost, "/spools/1/create"+q, j, "{}"); w.Code != http.StatusConflict {
		t.Fatalf("again: %d", w.Code)
	}

	if w := do(h, http.MethodPost, "/spools/7/create"+q, j, "{}"); w.Code != http.StatusConflict {
		t.Fatalf("not in stock: %d", w.Code)
	}
}
