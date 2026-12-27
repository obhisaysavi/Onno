//go:build darwin

package mountfs

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

type darwinDriver struct{}

func defaultOSDriver() OSDriver {
	return darwinDriver{}
}

func (darwinDriver) Probe() DriverProbeResult {
	setupHint := "Ensure macOS loopback networking and /sbin/mount_nfs are available, or use `onno sync`"

	if _, err := os.Stat("/sbin/mount_nfs"); err != nil {
		return DriverProbeResult{
			OS:         runtime.GOOS,
			Arch:       runtime.GOARCH,
			Driver:     "Loopback NFSv3 (no kext)",
			Available:  false,
			CGOEnabled: false,
			SetupHint:  setupHint,
			Detail:     fmt.Sprintf("/sbin/mount_nfs not found: %v", err),
		}
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return DriverProbeResult{
			OS:         runtime.GOOS,
			Arch:       runtime.GOARCH,
			Driver:     "Loopback NFSv3 (no kext)",
			Available:  false,
			CGOEnabled: false,
			SetupHint:  setupHint,
			Detail:     fmt.Sprintf("loopback bind 127.0.0.1:0 failed: %v", err),
		}
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	return DriverProbeResult{
		OS:         runtime.GOOS,
		Arch:       runtime.GOARCH,
		Driver:     "Loopback NFSv3 (no kext)",
		Available:  true,
		CGOEnabled: false,
		Detail:     fmt.Sprintf("loopback NFS bind verified on %s (/sbin/mount_nfs present, no kext)", addr),
	}
}

func (d darwinDriver) Mount(_ context.Context, _ *VirtualDrive, _ string) (ActiveDriverMount, error) {
	return nil, fmt.Errorf("onno mount: macOS loopback NFSv3 kernel mount is not supported yet (unverified on macOS); use `onno sync` for local folder sync: %w", ErrDriverUnavailable)
}

func (darwinDriver) Unmount(mountpoint string) error {
	if _, err := os.Stat("/sbin/umount"); err == nil {
		if out, err := exec.Command("/sbin/umount", mountpoint).CombinedOutput(); err != nil { //nolint:gosec // mountpoint is user-supplied CLI path.
			return fmt.Errorf("umount %s: %v (%s)", mountpoint, err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}
