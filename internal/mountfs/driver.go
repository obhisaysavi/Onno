package mountfs

import (
	"context"
	"errors"
	"fmt"
)

// ErrDriverUnavailable is returned when the host OS virtual filesystem runtime
// (WinFsp on Windows, FUSE3 on Linux, loopback NFS on macOS) is not installed or accessible.
var ErrDriverUnavailable = errors.New("OS mount driver unavailable")

// DriverProbeResult describes the availability and setup requirements of the host OS mount driver.
type DriverProbeResult struct {
	OS         string `json:"os"`
	Arch       string `json:"arch"`
	Driver     string `json:"driver"`
	Available  bool   `json:"available"`
	CGOEnabled bool   `json:"cgo_enabled"`
	SetupHint  string `json:"setup_hint,omitempty"`
	Detail     string `json:"detail"`
}

// ActiveDriverMount represents an active OS-level mount session that can be unmounted cleanly.
type ActiveDriverMount interface {
	Unmount() error
	Wait() error
}

// OSDriver abstracts platform-specific virtual filesystem adapters
// (WinFsp on Windows, FUSE3 on Linux, loopback NFS on macOS).
type OSDriver interface {
	Probe() DriverProbeResult
	Mount(ctx context.Context, vd *VirtualDrive, mountpoint string) (ActiveDriverMount, error)
	Unmount(mountpoint string) error
}

// ProbeDriver inspects the current host OS mount runtime without mounting anything.
func ProbeDriver() DriverProbeResult {
	return defaultOSDriver().Probe()
}

func driverUnavailableError(res DriverProbeResult) error {
	if res.SetupHint != "" {
		return fmt.Errorf("%w (%s): %s. %s", ErrDriverUnavailable, res.Driver, res.Detail, res.SetupHint)
	}
	return fmt.Errorf("%w (%s): %s", ErrDriverUnavailable, res.Driver, res.Detail)
}
