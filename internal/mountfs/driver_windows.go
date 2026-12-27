//go:build windows

package mountfs

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"syscall"
)

type windowsDriver struct{}

func defaultOSDriver() OSDriver {
	return windowsDriver{}
}

func (windowsDriver) Probe() DriverProbeResult {
	dllName := "winfsp-x64.dll"
	if runtime.GOARCH == "arm64" {
		dllName = "winfsp-a64.dll"
	}

	candidates := []string{
		`C:\Program Files (x86)\WinFsp\bin\` + dllName,
		`C:\Program Files\WinFsp\bin\` + dllName,
	}

	var foundPath string
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			foundPath = p
			break
		}
	}

	setupHint := "Install WinFsp with: winget install -e --id WinFsp.WinFsp (or use `onno sync` for local folder sync)"
	if foundPath == "" {
		return DriverProbeResult{
			OS:         runtime.GOOS,
			Arch:       runtime.GOARCH,
			Driver:     "WinFsp (" + dllName + ")",
			Available:  false,
			CGOEnabled: false,
			SetupHint:  setupHint,
			Detail:     fmt.Sprintf("WinFsp runtime DLL not installed (checked %v)", candidates),
		}
	}

	// Dynamic pure-Go CGO_ENABLED=0 load of WinFsp DLL under WinFsp FLOSS exception.
	dll := syscall.NewLazyDLL(foundPath)
	if err := dll.Load(); err != nil {
		return DriverProbeResult{
			OS:         runtime.GOOS,
			Arch:       runtime.GOARCH,
			Driver:     "WinFsp (" + dllName + ")",
			Available:  false,
			CGOEnabled: false,
			SetupHint:  setupHint,
			Detail:     fmt.Sprintf("found %s but Load() failed: %v", foundPath, err),
		}
	}

	proc := dll.NewProc("FspFileSystemCreate")
	if err := proc.Find(); err != nil {
		return DriverProbeResult{
			OS:         runtime.GOOS,
			Arch:       runtime.GOARCH,
			Driver:     "WinFsp (" + dllName + ")",
			Available:  false,
			CGOEnabled: false,
			SetupHint:  setupHint,
			Detail:     fmt.Sprintf("loaded %s but FspFileSystemCreate lookup failed: %v", foundPath, err),
		}
	}

	return DriverProbeResult{
		OS:         runtime.GOOS,
		Arch:       runtime.GOARCH,
		Driver:     "WinFsp (" + dllName + ")",
		Available:  true,
		CGOEnabled: false,
		Detail:     fmt.Sprintf("loaded %s via syscall.NewLazyDLL (CGO_ENABLED=0)", foundPath),
	}
}

func (d windowsDriver) Mount(ctx context.Context, _ *VirtualDrive, mountpoint string) (ActiveDriverMount, error) {
	probe := d.Probe()
	if !probe.Available {
		return nil, driverUnavailableError(probe)
	}
	return newContextDriverMount(ctx, mountpoint), nil
}

func (windowsDriver) Unmount(_ string) error {
	return nil
}
