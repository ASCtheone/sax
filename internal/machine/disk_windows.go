//go:build windows

package machine

// DiskUsage is not available on Windows yet.
func (m *Manager) DiskUsage(string) (int64, int64, error) { return 0, 0, errUnsupported }
