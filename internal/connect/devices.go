package connect

import (
	"context"

	"github.com/prusa3d/prusa-connect/sdk/deviceapi"

	"github.com/unstable-studios/spoolbook-connect/internal/bridge"
)

// JobsReader reads a printer's current and last print, and the printer
// (deviceapi.Client).
type JobsReader interface {
	Jobs(ctx context.Context, params deviceapi.JobsParams) (deviceapi.Jobs, error)
	Get(ctx context.Context, params deviceapi.GetParams) (deviceapi.Device, error)
}

// Devices is Connect's record of each printer's print, as bridge.Devices, and
// its name, as bridge.Names.
type Devices struct{ Fleet JobsReader }

func (d Devices) Jobs(ctx context.Context, deviceID string) (current, last *bridge.DeviceJob, err error) {
	ctx, cancel := context.WithTimeout(ctx, bridge.CallTimeout)
	defer cancel()

	jobs, err := d.Fleet.Jobs(ctx, deviceapi.JobsParams{ID: deviceID})
	if err != nil {
		return nil, nil, err
	}

	return jobOf(jobs.Current), jobOf(jobs.Last), nil
}

func jobOf(j *deviceapi.Job) *bridge.DeviceJob {
	if j == nil {
		return nil
	}

	return &bridge.DeviceJob{
		ID: j.ID, Path: j.Path, DisplayName: j.DisplayName,
		Started: j.Started, Ended: j.Ended, Outcome: j.Outcome,
	}
}

// Name is the printer's name in Connect.
func (d Devices) Name(ctx context.Context, deviceID string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, bridge.CallTimeout)
	defer cancel()

	device, err := d.Fleet.Get(ctx, deviceapi.GetParams{ID: deviceID})
	if err != nil {
		return "", err
	}

	return device.Name, nil
}
