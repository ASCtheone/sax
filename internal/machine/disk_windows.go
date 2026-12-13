//go:build windows

package machine

import (
	"fmt"
	"os"
	"path/filepath"
)

// DiskUsage is the size of the machine's WSL disk (a dynamic VHDX: its
// file size is what it uses).
func (m *Manager) DiskUsage(name string) (size, allocated int64, err error) {
	fi, err := os.Stat(m.DiskPath(name))
	if err != nil {
		return 0, 0, fmt.Errorf("data disk: %w", err)
	}
	return fi.Size(), fi.Size(), nil
}

// DiskPath is the file holding machine name's data.
func (m *Manager) DiskPath(name string) string {
	return filepath.Join(m.Dir(name), wslDir, "ext4.vhdx")
}
