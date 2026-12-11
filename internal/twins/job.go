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
	// Error is set when the plan couldn't be made at all: nothing was
	// applied, and twins haven't started.
	Error string `json:"error,omitempty"`
}

// ErrApplyUnread is the Job.Error for a plan that couldn't be read or kept.
const ErrApplyUnread = "Couldn't read Spoolbook or Materials. Try again."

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

// Begin marks an Apply running, refusing when one already runs. resume is
// for a job the store holds as running after a restart: it is taken up only
// when no Apply runs in this process.
func (r *Runner) Begin(ctx context.Context, resume bool) error {
	r.jobMu.Lock()
	defer r.jobMu.Unlock()

	if r.applying {
		return ErrJobRunning
	}

	held, err := r.Job(ctx)
	if err != nil {
		return err
	}

	if held != nil && held.State == JobRunning && !resume {
		return ErrJobRunning
	}

	if err := bridgekit.PutJSON(ctx, r.KV, jobKey, Job{State: JobRunning, Started: r.now()}); err != nil {
		return err
	}

	r.applying = true

	return nil
}

func (r *Runner) done() {
	r.jobMu.Lock()
	defer r.jobMu.Unlock()

	r.applying = false
}

// Apply makes the plan with the person's picks, keeps its progress, and then
// starts automatic twins. Call Begin first. A plan with nothing to change
// still starts them. Stopped (ctx done) the job stays running, to resume on
// the next start; any other failure ends it with Error set.
func (r *Runner) Apply(ctx context.Context, lib spoolbook.Library) (err error) {
	defer r.done()

	defer func() {
		if err != nil && ctx.Err() == nil {
			r.log().Warn("could not apply the plan", "error", err)
			// best effort: a job left running would refuse every Apply
			_ = r.end(context.WithoutCancel(ctx), Job{Error: ErrApplyUnread})
		}
	}()

	// plan and run under the run lock, as Sync does
	r.mu.Lock()
	defer r.mu.Unlock()

	in, err := r.Input(ctx, lib)
	if err != nil {
		return err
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

	rep := r.run(ctx, plan, in.Materials, func(now Report) {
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

	if _, err := r.UpdateState(ctx, func(s *State) { s.Started, s.Dismissed = r.now(), false }); err != nil {
		return err
	}

	job.Report = rep

	return r.end(ctx, job)
}

func (r *Runner) end(ctx context.Context, job Job) error {
	if job.Started.IsZero() {
		if held, err := r.Job(ctx); err == nil && held != nil {
			job.Started = held.Started
		}
	}

	job.State, job.Ended = JobDone, r.now()

	return bridgekit.PutJSON(ctx, r.KV, jobKey, job)
}
