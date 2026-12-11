package twins

import (
	"context"
	"errors"
	"time"

	"github.com/unstable-studios/spoolbook-connect/pkg/bridgekit"
	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

const jobKey = "twins/job"

// Job states.
const (
	JobRunning = "running"
	JobDone    = "done"
)

// Job is an Apply: the first plan made, with its progress. It is kept in the
// store, so a restart finds a running one and runs it again; every action is
// safe to make twice.
type Job struct {
	State   string    `json:"state"`
	Started time.Time `json:"started"`
	Ended   time.Time `json:"ended,omitzero"`
	// Total counts the actions to make, Undecided ones left out.
	Total  int    `json:"total"`
	Report Report `json:"report"`
}

// ErrJobRunning refuses a second Apply while one runs.
var ErrJobRunning = errors.New("twins: an apply is running")

// Job reads the last Apply, nil for none.
func (r *Runner) Job(ctx context.Context) (*Job, error) {
	var j Job

	err := bridgekit.GetJSON(ctx, r.KV, jobKey, &j)
	if errors.Is(err, bridgekit.ErrNotFound) {
		return nil, nil
	}

	if err != nil {
		return nil, err
	}

	return &j, nil
}

// Begin marks an Apply running, refusing when one already is (unless resume
// is set: the same job, found running after a restart).
func (r *Runner) Begin(ctx context.Context, resume bool) error {
	r.jobMu.Lock()
	defer r.jobMu.Unlock()

	held, err := r.Job(ctx)
	if err != nil {
		return err
	}

	if held != nil && held.State == JobRunning && !resume {
		return ErrJobRunning
	}

	return bridgekit.PutJSON(ctx, r.KV, jobKey, Job{State: JobRunning, Started: r.now()})
}

// Apply makes the plan with the person's picks, keeps its progress, and then
// starts automatic twins. Call Begin first.
func (r *Runner) Apply(ctx context.Context, lib spoolbook.Library) error {
	in, err := r.Input(ctx, lib)
	if err != nil {
		return r.end(ctx, Report{Failed: []Failure{{Reason: err.Error()}}})
	}

	plan := Build(in)
	total := 0

	for _, g := range plan.Groups {
		for _, a := range g.Actions {
			if a.Kind != Undecided {
				total++
			}
		}
	}

	job := Job{State: JobRunning, Started: r.now(), Total: total}
	if err := bridgekit.PutJSON(ctx, r.KV, jobKey, job); err != nil {
		return err
	}

	rep := r.Run(ctx, plan, in.Materials, func(now Report) {
		job.Report = now
		if err := bridgekit.PutJSON(ctx, r.KV, jobKey, job); err != nil {
			r.log().Warn("could not keep the apply's progress", "error", err)
		}
	})

	if ctx.Err() != nil {
		return ctx.Err() // stopped: still running, resumed on the next start
	}

	if err := r.KeepEnds(ctx, plan, in.Ends, rep); err != nil {
		r.log().Warn("could not keep the links' ends", "error", err)
	}

	state, err := r.State(ctx)
	if err != nil {
		return err
	}

	state.Started, state.Dismissed = r.now(), false
	if err := r.SetState(ctx, state); err != nil {
		return err
	}

	return r.end(ctx, rep)
}

func (r *Runner) end(ctx context.Context, rep Report) error {
	job, err := r.Job(ctx)
	if err != nil || job == nil {
		job = &Job{Started: r.now()}
	}

	job.State, job.Ended, job.Report = JobDone, r.now(), rep

	return bridgekit.PutJSON(ctx, r.KV, jobKey, job)
}
