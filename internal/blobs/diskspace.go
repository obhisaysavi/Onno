package blobs

import (
	"fmt"
	"math"
)

// DiskStats reports filesystem capacity and available free space for a directory.
type DiskStats struct {
	TotalBytes uint64
	FreeBytes  uint64
}

// DiskSpaceFunc returns DiskStats for a given directory path.
type DiskSpaceFunc func(path string) (DiskStats, error)

// ReservePolicy configures the disk safety reserve guard: clamp(percent of disk, min, max).
type ReservePolicy struct {
	Percent  float64
	MinBytes int64
	MaxBytes int64
}

// DefaultReservePolicy returns the spec-defined 5% reserve clamped to [1 GiB, 10 GiB].
func DefaultReservePolicy() ReservePolicy {
	return ReservePolicy{
		Percent:  5.0,
		MinBytes: 1 << 30,  // 1 GiB
		MaxBytes: 10 << 30, // 10 GiB
	}
}

// ComputeReserve calculates the required safety reserve in bytes for a disk of totalBytes.
func ComputeReserve(totalBytes uint64, policy ReservePolicy) uint64 {
	pct := policy.Percent
	if pct < 0 {
		pct = 0
	}
	reserveFloat := float64(totalBytes) * (pct / 100.0)
	var reserve uint64
	if reserveFloat >= float64(math.MaxUint64) {
		reserve = math.MaxUint64
	} else {
		reserve = uint64(reserveFloat)
	}
	if policy.MinBytes > 0 {
		minU := uint64(policy.MinBytes) //nolint:gosec // guarded by > 0
		if reserve < minU {
			reserve = minU
		}
	}
	if policy.MaxBytes > 0 {
		maxU := uint64(policy.MaxBytes) //nolint:gosec // guarded by > 0
		if reserve > maxU {
			reserve = maxU
		}
	}
	return reserve
}

// CheckDiskReserve verifies that path has enough free space for neededBytes while keeping the safety reserve intact.
func CheckDiskReserve(path string, neededBytes int64, policy ReservePolicy, statsFn DiskSpaceFunc) error {
	if statsFn == nil {
		statsFn = defaultDiskSpace
	}
	stats, err := statsFn(path)
	if err != nil {
		return fmt.Errorf("blobs: stat disk space: %w", err)
	}
	reserve := ComputeReserve(stats.TotalBytes, policy)
	var need uint64
	if neededBytes > 0 {
		need = uint64(neededBytes)
	}
	if stats.FreeBytes < reserve || stats.FreeBytes-reserve < need {
		return fmt.Errorf("%w: free=%d reserve=%d needed=%d", ErrInsufficientStorage, stats.FreeBytes, reserve, need)
	}
	return nil
}
