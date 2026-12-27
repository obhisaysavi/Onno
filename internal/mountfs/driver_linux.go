//go:build linux

package mountfs

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

type linuxDriver struct{}

func defaultOSDriver() OSDriver {
	return linuxDriver{}
}

func (linuxDriver) Probe() DriverProbeResult {
	setupHint := "Install FUSE3 with: sudo apt-get install -y fuse3 (Debian/Ubuntu) or sudo dnf install -y fuse3 (Fedora/RHEL), or use `onno sync`"

	f, err := os.OpenFile("/dev/fuse", os.O_RDWR, 0)
	if err != nil {
		return DriverProbeResult{
			OS:         runtime.GOOS,
			Arch:       runtime.GOARCH,
			Driver:     "FUSE3 (/dev/fuse)",
			Available:  false,
			CGOEnabled: false,
			SetupHint:  setupHint,
			Detail:     fmt.Sprintf("/dev/fuse not accessible: %v", err),
		}
	}
	_ = f.Close()

	out, err := exec.Command("fusermount3", "--version").CombinedOutput()
	if err != nil {
		return DriverProbeResult{
			OS:         runtime.GOOS,
			Arch:       runtime.GOARCH,
			Driver:     "FUSE3 (/dev/fuse)",
			Available:  false,
			CGOEnabled: false,
			SetupHint:  setupHint,
			Detail:     fmt.Sprintf("/dev/fuse accessible but fusermount3 missing: %v", err),
		}
	}

	return DriverProbeResult{
		OS:         runtime.GOOS,
		Arch:       runtime.GOARCH,
		Driver:     "FUSE3 (/dev/fuse)",
		Available:  true,
		CGOEnabled: false,
		Detail:     fmt.Sprintf("/dev/fuse accessible (O_RDWR); %s", strings.TrimSpace(string(out))),
	}
}

func (d linuxDriver) Mount(_ context.Context, _ *VirtualDrive, _ string) (ActiveDriverMount, error) {
	return nil, fmt.Errorf("onno mount: Linux FUSE3 kernel mount is not supported yet (unverified on Linux); use `onno sync` for local folder sync: %w", ErrDriverUnavailable)
}

func (linuxDriver) Unmount(mountpoint string) error {
	if _, err := exec.LookPath("fusermount3"); err == nil {
		if out, err := exec.Command("fusermount3", "-u", mountpoint).CombinedOutput(); err != nil { //nolint:gosec // mountpoint is user-supplied CLI path.
			return fmt.Errorf("fusermount3 -u %s: %v (%s)", mountpoint, err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	return nil
}
