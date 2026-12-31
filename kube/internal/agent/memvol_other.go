//go:build !linux

package agent

import "errors"

// mountTmpfs needs Linux: elsewhere a memory-backed emptyDir is each
// container's own tmpfs.
func mountTmpfs(string, int64) error { return errors.New("tmpfs mounts need Linux") }

func unmountTmpfs(string) error { return nil }

// mounted: no mounts of the agent's own off Linux.
func mounted(string) bool { return false }
