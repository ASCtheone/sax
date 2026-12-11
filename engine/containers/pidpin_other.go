//go:build !linux

package containers

// pinProcess: the engine runs on Linux; elsewhere (unit tests) every
// process counts as alive.
func pinProcess(int) (func() bool, func(), error) {
	return func() bool { return true }, func() {}, nil
}
