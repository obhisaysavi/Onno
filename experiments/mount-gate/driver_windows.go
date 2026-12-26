//go:build windows

package mountgate

import (
	"fmt"
	"os"
	"runtime"
	"syscall"
)

// ProbeHostDriver checks Windows WinFsp DLL availability via syscall.NewLazyDLL,
// demonstrating CGO_ENABLED=0 dynamic loading feasibility on Windows amd64/arm64.
func ProbeHostDriver() DriverProbeResult {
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

	if foundPath == "" {
		return DriverProbeResult{
			OS:         runtime.GOOS,
			Arch:       runtime.GOARCH,
			Driver:     "WinFsp (" + dllName + ")",
			Available:  false,
			CGOEnabled: false,
			Detail:     fmt.Sprintf("WinFsp runtime DLL not installed (checked %v); syscall.NewLazyDLL probe compiled cleanly with CGO_ENABLED=0", candidates),
		}
	}

	// Prove pure-Go CGO_ENABLED=0 dynamic loading of WinFsp DLL.
	dll := syscall.NewLazyDLL(foundPath)
	if err := dll.Load(); err != nil {
		return DriverProbeResult{
			OS:         runtime.GOOS,
			Arch:       runtime.GOARCH,
			Driver:     "WinFsp (" + dllName + ")",
			Available:  false,
			CGOEnabled: false,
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
			Detail:     fmt.Sprintf("loaded %s but FspFileSystemCreate lookup failed: %v", foundPath, err),
		}
	}

	return DriverProbeResult{
		OS:         runtime.GOOS,
		Arch:       runtime.GOARCH,
		Driver:     "WinFsp (" + dllName + ")",
		Available:  true,
		CGOEnabled: false,
		Detail:     fmt.Sprintf("loaded %s via syscall.NewLazyDLL (CGO_ENABLED=0) and resolved FspFileSystemCreate", foundPath),
	}
}
