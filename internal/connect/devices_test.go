package connect

import (
	"context"
	"errors"
	"testing"

	"github.com/prusa3d/prusa-connect/sdk/deviceapi"
)

type fakeFleet struct{ devices map[string]deviceapi.Device }

func (f fakeFleet) Jobs(context.Context, deviceapi.JobsParams) (deviceapi.Jobs, error) {
	return deviceapi.Jobs{}, nil
}

func (f fakeFleet) Get(_ context.Context, p deviceapi.GetParams) (deviceapi.Device, error) {
	d, ok := f.devices[p.ID]
	if !ok {
		return deviceapi.Device{}, errors.New("no such device")
	}

	return d, nil
}

func TestDevicesName(t *testing.T) {
	t.Parallel()

	d := Devices{Fleet: fakeFleet{devices: map[string]deviceapi.Device{"p1": {ID: "p1", Name: "XL"}}}}

	if name, err := d.Name(context.Background(), "p1"); err != nil || name != "XL" {
		t.Errorf("name = %q, %v", name, err)
	}

	if _, err := d.Name(context.Background(), "p2"); err == nil {
		t.Error("no error for an unknown printer")
	}
}
