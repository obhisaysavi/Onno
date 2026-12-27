//go:build !windows

package mountfs

import (
	"runtime"
	"syscall"
)

func peakOSRSSBytes() (uint64, error) {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return 0, err
	}
	if runtime.GOOS == "darwin" {
		// On macOS, Maxrss is already in bytes.
		return uint64(ru.Maxrss), nil //nolint:gosec // Maxrss is non-negative.
	}
	// On Linux/BSD, Maxrss is in KiB.
	return uint64(ru.Maxrss) * 1024, nil //nolint:gosec // Maxrss is non-negative.
}
