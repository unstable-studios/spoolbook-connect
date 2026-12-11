package twins

import (
	"context"
	"errors"
	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
	"testing"
)

func TestApplyMakesThePlanAndStartsTwins(t *testing.T) {
	m := &fakeMaterials{}
	r, _ := runner(m)
	ctx := context.Background()

	if err := r.Begin(ctx, false); err != nil {
		t.Fatal(err)
	}

	if err := r.Begin(ctx, false); !errors.Is(err, ErrJobRunning) {
		t.Fatalf("second Begin: %v", err)
	}

	// a job running in this process isn't taken up again as a restart's
	if err := r.Begin(ctx, true); !errors.Is(err, ErrJobRunning) {
		t.Fatalf("resume while applying: %v", err)
	}

	if err := r.Apply(ctx, shelf().Library); err != nil {
		t.Fatal(err)
	}

	job, err := r.Job(ctx)
	if err != nil || job == nil || job.State != JobDone || job.Total != 5 || job.Report.Done != 5 || job.Ended.IsZero() {
		t.Fatalf("job %+v %v", job, err)
	}

	state, _ := r.State(ctx)
	if state.Started.IsZero() || state.Dismissed {
		t.Fatalf("state %+v", state)
	}

	if err := r.Begin(ctx, false); err != nil {
		t.Fatalf("Begin after a finished job: %v", err)
	}
}

func TestApplyStoppedStaysRunning(t *testing.T) {
	r, _ := runner(&fakeMaterials{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_ = r.Begin(context.Background(), false)

	if err := r.Apply(ctx, shelf().Library); err == nil {
		t.Fatal("a stopped Apply reported done")
	}

	job, _ := r.Job(context.Background())
	if job == nil || job.State != JobRunning {
		t.Fatalf("job %+v, want it left running to resume", job)
	}

	if s, _ := r.State(context.Background()); !s.Started.IsZero() {
		t.Fatal("a stopped Apply started twins")
	}
}

func TestApplyWithNothingToChangeStartsTwins(t *testing.T) {
	r, _ := runner(&fakeMaterials{})
	ctx := context.Background()

	_ = r.Begin(ctx, false)

	if err := r.Apply(ctx, spoolbook.Library{}); err != nil {
		t.Fatal(err)
	}

	if s, _ := r.State(ctx); s.Started.IsZero() {
		t.Fatal("an empty plan didn't start twins")
	}
}

func TestApplyThatCantReadEndsWithAnError(t *testing.T) {
	r, _ := runner(&fakeMaterials{})
	r.Materials = failingStock{}
	ctx := context.Background()

	_ = r.Begin(ctx, false)

	if err := r.Apply(ctx, shelf().Library); err == nil {
		t.Fatal("Apply reported success")
	}

	job, _ := r.Job(ctx)
	if job == nil || job.State != JobDone || job.Error != ErrApplyUnread {
		t.Fatalf("job %+v", job)
	}

	if s, _ := r.State(ctx); !s.Started.IsZero() {
		t.Fatal("a failed Apply started twins")
	}

	if err := r.Begin(ctx, false); err != nil {
		t.Fatalf("a new Apply after a failed one: %v", err)
	}
}

type failingStock struct{ Materials }

func (failingStock) Stock(context.Context) ([]MSpool, error) {
	return nil, errors.New("materials down")
}
