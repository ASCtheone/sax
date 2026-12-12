//go:build !windows

package machine

import "errors"

// RunWSLDaemon runs a machine in WSL: Windows only.
func RunWSLDaemon(state, name, image string) error {
	return errors.New("WSL machines run on Windows only")
}
