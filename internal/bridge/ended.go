package bridge

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/unstable-studios/spoolbook-connect/pkg/bridgekit"
)

const endedPrefix = "ended/"

// endedKept is how many ended prints are kept per printer: all that Connect can
// replay, which is a printer's last 32 events, at two or more per print.
const endedKept = 16

// endedJob is a print that settled or was forgotten. Its start can come again,
// as a window cut short is read again, and would take the weights of now.
type endedJob struct {
	JobID string `json:"job_id"`
	// JobStarted tells a number a printer uses again apart.
	JobStarted time.Time `json:"job_started"`
}

// ended is a printer's last ended prints.
func (b *Bridge) ended(ctx context.Context, deviceID string) ([]endedJob, error) {
	var ended []endedJob

	err := bridgekit.GetJSON(ctx, b.KV, endedPrefix+deviceID, &ended)
	if errors.Is(err, bridgekit.ErrNotFound) || errors.Is(err, bridgekit.ErrUnreadable) {
		return nil, nil
	}

	return ended, err
}

// noteEnded adds a print to them, before its record goes. The caller holds
// settleMu.
func (b *Bridge) noteEnded(ctx context.Context, job Job) error {
	ended, err := b.ended(ctx, job.DeviceID)
	if err != nil {
		return err
	}

	if wasEnded(ended, job.JobID, job.JobStarted) {
		return nil
	}

	ended = append(ended, endedJob{JobID: job.JobID, JobStarted: job.JobStarted})

	return bridgekit.PutJSON(ctx, b.KV, endedPrefix+job.DeviceID, ended[max(len(ended)-endedKept, 0):])
}

func wasEnded(ended []endedJob, jobID string, started time.Time) bool {
	return slices.ContainsFunc(ended, func(e endedJob) bool {
		return e.JobID == jobID && e.JobStarted.Equal(started)
	})
}

// over says whether the print of a start is over already: it ended, or the
// printer has a later one open. open are the prints in progress.
func (b *Bridge) over(ctx context.Context, deviceID string, ev JobStarted, open []Job) (bool, error) {
	ended, err := b.ended(ctx, deviceID)
	if err != nil {
		return false, err
	}

	if wasEnded(ended, ev.JobID, ev.Started) {
		return true, nil
	}

	for _, o := range open {
		if o.DeviceID == deviceID && !ev.Started.IsZero() && o.JobStarted.After(ev.Started) {
			b.Log.Info("a print's start came after a later print's; not recorded", "printer", deviceID, "job", ev.JobID)
			return true, nil
		}
	}

	return false, nil
}
