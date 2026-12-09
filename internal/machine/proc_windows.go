//go:build windows

package machine

import "errors"

var errUnsupported = errors.New("container machines are not supported on Windows yet (roadmap phase 6)")

func spawnDetached(string, []string, string) (int, <-chan struct{}, error) {
	return 0, nil, errUnsupported
}

func processAlive(int) bool { return false }

func terminate(int, bool) error { return errUnsupported }
