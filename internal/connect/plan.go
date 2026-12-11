package connect

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/unstable-studios/spoolbook-connect/internal/setup"
	"github.com/unstable-studios/spoolbook-connect/internal/twins"
)

// PlanColor is a spoolbook color a person can pick for a Materials material.
type PlanColor struct {
	Key    string `json:"key"`
	Brand  string `json:"brand"`
	Name   string `json:"name"`
	Color  string `json:"color"`
	Swatch string `json:"swatch,omitempty"`
}

// PlanAnswer is GET /plan: the plan with the person's picks, what it would
// do, and where it stands.
type PlanAnswer struct {
	// Review is set until the first plan is applied: the Spools page opens on
	// it unless Dismissed.
	Review    bool           `json:"review"`
	Dismissed bool           `json:"dismissed"`
	Plan      twins.Plan     `json:"plan"`
	Counts    map[string]int `json:"counts"`
	Colors    []PlanColor    `json:"colors"`
	Picks     twins.Picks    `json:"picks"`
	Job       *twins.Job     `json:"job,omitempty"`
}

// maxPicks bounds a picks body.
const maxPicks = 256 << 10

func (rt *Routes) planRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /plan", rt.plan)
	mux.HandleFunc("PUT /plan/picks", rt.guarded(rt.putPicks))
	mux.HandleFunc("POST /plan/apply", rt.guarded(rt.apply))
	mux.HandleFunc("POST /plan/dismiss", rt.guarded(rt.dismiss))
	mux.HandleFunc("GET /plan/job", rt.job)
}

// planNow builds the plan from the library, Materials and the store; it
// writes the answer's refusal itself and answers false when it did.
func (rt *Routes) planNow(w http.ResponseWriter, r *http.Request) (PlanAnswer, bool) {
	if rt.Twins == nil {
		refuse(w, http.StatusServiceUnavailable, "starting", "Starting. Try again in a moment.")
		return PlanAnswer{}, false
	}

	if why := rt.Setup(); why != "" && why != setup.Unreachable {
		refuse(w, http.StatusConflict, "not-set-up", why)
		return PlanAnswer{}, false
	}

	lib, stale, err := rt.readLibrary(r.Context())

	switch {
	case err == errNotSetUp:
		refuse(w, http.StatusConflict, "not-set-up", "Connect a library first.")
		return PlanAnswer{}, false
	case err != nil || stale:
		// a plan from an old read could add twins spoolbook already has
		refuse(w, http.StatusBadGateway, "spoolbook", "Can't read the library from Spoolbook. Try again in a minute.")
		return PlanAnswer{}, false
	}

	in, err := rt.Twins.Input(r.Context(), *lib)
	if err != nil {
		rt.log().Warn("could not read what a plan needs", "error", err)
		refuse(w, http.StatusBadGateway, "materials", "Can't read the spools in Materials. Try again.")

		return PlanAnswer{}, false
	}

	state, err := rt.Twins.State(r.Context())
	if err != nil {
		refuse(w, http.StatusBadGateway, "store", "Can't read the plan's state. Try again.")
		return PlanAnswer{}, false
	}

	job, err := rt.Twins.Job(r.Context())
	if err != nil {
		refuse(w, http.StatusBadGateway, "store", "Can't read the plan's state. Try again.")
		return PlanAnswer{}, false
	}

	plan := twins.Build(in)
	a := PlanAnswer{
		Review: state.Started.IsZero(), Dismissed: state.Dismissed, Plan: plan, Picks: state.Picks, Job: job,
		Counts: map[string]int{}, Colors: []PlanColor{},
	}

	for _, k := range []twins.Kind{twins.Link, twins.AddToMaterials, twins.AddToSpoolbook, twins.Merge, twins.Undecided, twins.Archive, twins.Finish} {
		a.Counts[string(k)] = plan.Count(k)
	}

	for _, f := range lib.Filaments {
		for _, c := range f.Colors {
			swatch := ""
			if len(c.Swatch) > 0 {
				swatch = c.Swatch[0]
			}

			a.Colors = append(a.Colors, PlanColor{Key: f.ID + "/" + c.ID, Brand: f.Brand, Name: f.Name, Color: c.Name, Swatch: swatch})
		}
	}

	return a, true
}

func (rt *Routes) plan(w http.ResponseWriter, r *http.Request) {
	noStore(w)

	if a, ok := rt.planNow(w, r); ok {
		answer(w, http.StatusOK, a)
	}
}

func (rt *Routes) putPicks(w http.ResponseWriter, r *http.Request) {
	if rt.Twins == nil {
		refuse(w, http.StatusServiceUnavailable, "starting", "Starting. Try again in a moment.")
		return
	}

	var picks twins.Picks

	raw, err := io.ReadAll(io.LimitReader(r.Body, maxPicks+1))
	if err != nil || len(raw) > maxPicks || json.Unmarshal(raw, &picks) != nil {
		refuse(w, http.StatusBadRequest, "body", "Send the picks as JSON.")
		return
	}

	if _, err := rt.Twins.UpdateState(r.Context(), func(s *twins.State) { s.Picks = picks }); err != nil {
		refuse(w, http.StatusBadGateway, "store", "Can't keep the picks. Try again.")
		return
	}

	rt.plan(w, r)
}

func (rt *Routes) apply(w http.ResponseWriter, r *http.Request) {
	if rt.Twins == nil {
		refuse(w, http.StatusServiceUnavailable, "starting", "Starting. Try again in a moment.")
		return
	}

	if why := rt.Setup(); why != "" && why != setup.Unreachable {
		refuse(w, http.StatusConflict, "not-set-up", why)
		return
	}

	// a plan applied from an old read could add twins spoolbook already has
	lib, stale, err := rt.readLibrary(r.Context())

	switch {
	case err == errNotSetUp:
		refuse(w, http.StatusConflict, "not-set-up", "Connect a library first.")
		return
	case err != nil || stale:
		refuse(w, http.StatusBadGateway, "spoolbook", "Can't read the library from Spoolbook. Try again in a minute.")
		return
	}

	switch err := rt.Twins.Begin(r.Context(), false); {
	case errors.Is(err, twins.ErrJobRunning):
		refuse(w, http.StatusConflict, "running", "The plan is already being applied. Wait for it to finish.")
		return
	case err != nil:
		refuse(w, http.StatusBadGateway, "store", "Can't start applying the plan. Try again.")
		return
	}

	go func() {
		// Apply ends the job with its error itself
		_ = rt.Twins.Apply(rt.background(), *lib)
	}()

	rt.answerJob(w, r, http.StatusAccepted)
}

func (rt *Routes) dismiss(w http.ResponseWriter, r *http.Request) {
	if rt.Twins == nil {
		refuse(w, http.StatusServiceUnavailable, "starting", "Starting. Try again in a moment.")
		return
	}

	if _, err := rt.Twins.UpdateState(r.Context(), func(s *twins.State) { s.Dismissed = true }); err != nil {
		refuse(w, http.StatusBadGateway, "store", "Can't put the plan off. Try again.")
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (rt *Routes) job(w http.ResponseWriter, r *http.Request) {
	noStore(w)

	if rt.Twins == nil {
		refuse(w, http.StatusServiceUnavailable, "starting", "Starting. Try again in a moment.")
		return
	}

	rt.answerJob(w, r, http.StatusOK)
}

// JobAnswer is GET /plan/job: the last Apply, null for none.
type JobAnswer struct {
	Job *twins.Job `json:"job"`
}

func (rt *Routes) answerJob(w http.ResponseWriter, r *http.Request, status int) {
	job, err := rt.Twins.Job(r.Context())
	if err != nil {
		refuse(w, http.StatusBadGateway, "store", "Can't read the plan's progress. Try again.")
		return
	}

	answer(w, status, JobAnswer{job})
}

// background is the process's context for work that outlives a request.
func (rt *Routes) background() context.Context {
	if rt.Background == nil {
		return context.Background()
	}

	return rt.Background
}
