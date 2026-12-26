//go:build !windows

package blobs

import "syscall"

func defaultDiskSpace(path string) (DiskStats, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return DiskStats{}, err
	}
	bsize := uint64(st.Bsize) //nolint:gosec // filesystem block size is positive.
	return DiskStats{
		TotalBytes: st.Blocks * bsize,
		FreeBytes:  st.Bavail * bsize,
	}, nil
}
