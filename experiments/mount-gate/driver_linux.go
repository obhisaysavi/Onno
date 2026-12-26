//go:build linux

package mountgate

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// ProbeHostDriver checks Linux /dev/fuse and fusermount3 availability.
func ProbeHostDriver() DriverProbeResult {
	f, err := os.OpenFile("/dev/fuse", os.O_RDWR, 0)
	if err != nil {
		return DriverProbeResult{
			OS:         runtime.GOOS,
			Arch:       runtime.GOARCH,
			Driver:     "FUSE3 (/dev/fuse)",
			Available:  false,
			CGOEnabled: false,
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
			Detail:     fmt.Sprintf("/dev/fuse openable (O_RDWR) but fusermount3 missing: %v", err),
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
