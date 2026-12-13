//go:build !windows

package machine

func pipeExists(string) bool { return false }
