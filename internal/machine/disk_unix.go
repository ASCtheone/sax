//go:build !windows

package machine

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// DiskUsage returns the data disk's size and the bytes it really uses on
// the host (it is sparse).
func (m *Manager) DiskUsage(name string) (size, allocated int64, err error) {
	fi, err := os.Stat(m.DiskPath(name))
	if err != nil {
		return 0, 0, fmt.Errorf("data disk: %w", err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fi.Size(), fi.Size(), nil
	}
	return fi.Size(), st.Blocks * 512, nil
}

// DiskPath is the file holding machine name's data.
func (m *Manager) DiskPath(name string) string { return filepath.Join(m.Dir(name), dataDisk) }
