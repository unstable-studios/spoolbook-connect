package twins

import (
	"context"
	"errors"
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

	if err := r.Begin(ctx, true); err != nil {
		t.Fatalf("resume: %v", err)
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
