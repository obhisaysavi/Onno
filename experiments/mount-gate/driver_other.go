//go:build !windows && !linux

package mountgate

import "runtime"

// ProbeHostDriver reports loopback NFS (no kext) readiness on macOS/other Unix targets.
func ProbeHostDriver() DriverProbeResult {
	return DriverProbeResult{
		OS:         runtime.GOOS,
		Arch:       runtime.GOARCH,
		Driver:     "Loopback NFSv3 (no kext)",
		Available:  runtime.GOOS == "darwin",
		CGOEnabled: false,
		Detail:     "pure-Go loopback NFSv3 server uses stdlib net.Listen (CGO_ENABLED=0); mount_nfs verification requires a macOS host",
	}
}
