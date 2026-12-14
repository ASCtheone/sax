package machine

import (
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"syscall"
	"time"
)

// On Linux, sax runs containers on the host itself: the default machine is
// the sax engine (and its BuildKit) installed as systemd services, not a VM.
const (
	nativeEngineSock   = "/run/sax/engine.sock"
	nativeBuildkitSock = "/run/sax/buildkit/buildkitd.sock"
)

// goos is runtime.GOOS; tests change it.
var goos = runtime.GOOS

// goarch is runtime.GOARCH; tests change it.
var goarch = runtime.GOARCH

// ErrNotRunning marks an engine socket that nothing is serving.
var ErrNotRunning = errors.New("not running")

// ErrNoAccess marks an engine socket the user may not use (not in the sax
// group); waiting does not help.
var ErrNoAccess = errors.New("no access")

// Native reports whether machine name is the sax engine on this host
// rather than a VM: the default machine, on Linux.
func Native(name string) bool { return goos == "linux" && name == DefaultName }

// NativeOnly reports whether this OS has no machines (VMs) at all, only the
// engine on the host.
func NativeOnly() bool { return goos == "linux" }

// NativeSockets returns the host engine's Docker API and BuildKit sockets:
// $SAX_ENGINE_SOCK and $SAX_BUILDKIT_SOCK, else where the systemd units
// put them.
func NativeSockets() (engine, buildkit string) {
	engine, buildkit = os.Getenv("SAX_ENGINE_SOCK"), os.Getenv("SAX_BUILDKIT_SOCK")
	if engine == "" {
		engine = nativeEngineSock
	}
	if buildkit == "" {
		buildkit = nativeBuildkitSock
	}
	return engine, buildkit
}

// CheckSocket says why the socket of the systemd service unit can't be
// used: nothing serves it (ErrNotRunning), or this user may not open it.
func CheckSocket(path, unit string) error {
	notRunning := fmt.Errorf("%w: %s is not running on this host (no %s): sudo systemctl enable --now %s",
		ErrNotRunning, unit, path, unit)
	noAccess := fmt.Errorf("%w to %s: add yourself to the sax group (sudo usermod -aG sax $USER) and log in again",
		ErrNoAccess, path)
	_, err := os.Stat(path)
	if err == nil {
		var c net.Conn
		if c, err = net.DialTimeout("unix", path, 2*time.Second); err == nil {
			return c.Close()
		}
	}
	switch {
	case errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED):
		return notRunning
	case errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM):
		return noAccess
	}
	return err
}

// OverrideOS makes the package act as on goos until restore is called; for
// tests of callers, which can't set goos.
func OverrideOS(os string) (restore func()) {
	old := goos
	goos = os
	return func() { goos = old }
}
