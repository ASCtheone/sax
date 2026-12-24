//go:build windows

package cmmonitor

import (
	"fmt"

	"golang.org/x/sys/windows"
)

// StatDisk is the usage of the volume holding path.
func StatDisk(path string) (DiskUsage, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return DiskUsage{}, fmt.Errorf("disk space of %s: %w", path, err)
	}
	var free, total, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(p, &free, &total, &totalFree); err != nil {
		return DiskUsage{}, fmt.Errorf("disk space of %s: %w", path, err)
	}
	return DiskUsage{Path: path, Total: total, Free: free}, nil
}
