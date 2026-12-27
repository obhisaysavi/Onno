//go:build !windows && !linux && !darwin

package mountfs

import (
	"context"
	"runtime"
)

type otherDriver struct{}

func defaultOSDriver() OSDriver {
	return otherDriver{}
}

func (otherDriver) Probe() DriverProbeResult {
	return DriverProbeResult{
		OS:         runtime.GOOS,
		Arch:       runtime.GOARCH,
		Driver:     "unsupported",
		Available:  false,
		CGOEnabled: false,
		SetupHint:  "Virtual drive mounting is not supported on this OS; use `onno sync` for local folder sync",
		Detail:     "no virtual filesystem adapter available for " + runtime.GOOS,
	}
}

func (d otherDriver) Mount(_ context.Context, _ *VirtualDrive, _ string) (ActiveDriverMount, error) {
	return nil, driverUnavailableError(d.Probe())
}

func (otherDriver) Unmount(_ string) error {
	return nil
}
