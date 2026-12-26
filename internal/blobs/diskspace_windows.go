//go:build windows

package blobs

import (
	"golang.org/x/sys/windows"
)

func defaultDiskSpace(path string) (DiskStats, error) {
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return DiskStats{}, err
	}
	var freeBytesAvailable, totalBytes, totalFreeBytes uint64
	if err := windows.GetDiskFreeSpaceEx(ptr, &freeBytesAvailable, &totalBytes, &totalFreeBytes); err != nil {
		return DiskStats{}, err
	}
	return DiskStats{
		TotalBytes: totalBytes,
		FreeBytes:  freeBytesAvailable,
	}, nil
}
