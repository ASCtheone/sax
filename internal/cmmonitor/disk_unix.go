//go:build !windows

package cmmonitor

import (
	"fmt"
	"syscall"
)

// StatDisk is the usage of the filesystem holding path.
func StatDisk(path string) (DiskUsage, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return DiskUsage{}, fmt.Errorf("statfs %s: %w", path, err)
	}
	bs := uint64(st.Bsize) // int64 on Linux, uint32 on macOS
	return DiskUsage{Path: path, Total: uint64(st.Blocks) * bs, Free: uint64(st.Bavail) * bs}, nil
}
