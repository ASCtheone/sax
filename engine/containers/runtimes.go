package containers

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/moby/moby/api/types/container"

	"github.com/asc/sax/engine/errs"
)

// Runtimes is the engine's table of OCI runtimes, as dockerd's
// --add-runtime: a name (docker run --runtime NAME) for each containerd
// shim. A runtime whose shim runs each container in its own virtual
// machine (sax's own io.containerd.saxvm*, Kata Containers'
// io.containerd.kata*) is a VM runtime, and gets
// the VM restrictions however it is picked; the one named by SetVM is what
// --isolation vm uses.
type Runtimes struct {
	shims map[string]string
	vm    string
}

// DefaultRuntime is runc, as dockerd's.
const DefaultRuntime = "runc"

const runcShim = "io.containerd.runc.v2"

var runtimeName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

// DefaultRuntimes is runc alone.
func DefaultRuntimes() Runtimes {
	return Runtimes{shims: map[string]string{DefaultRuntime: runcShim}}
}

// vmShim reports whether a containerd shim type runs containers in VMs.
func vmShim(shim string) bool {
	return strings.HasPrefix(shim, "io.containerd.saxvm") || strings.HasPrefix(shim, "io.containerd.kata")
}

// Add registers name for containerd shim type shim (io.containerd.NAME.vN).
func (r *Runtimes) Add(name, shim string) error {
	if !runtimeName.MatchString(name) {
		return fmt.Errorf("runtime name %q: only [a-zA-Z0-9][a-zA-Z0-9_.-] are allowed", name)
	}
	if shim == "" {
		return fmt.Errorf("runtime %s: no shim type", name)
	}
	if name == DefaultRuntime && shim != runcShim {
		return fmt.Errorf("runtime %s is built in", name)
	}
	m := make(map[string]string, len(r.shims)+1)
	for k, v := range r.shims {
		m[k] = v
	}
	m[name] = shim
	r.shims = m
	return nil
}

// SetVM makes name --isolation vm's runtime; it must be a VM runtime.
func (r *Runtimes) SetVM(name string) error {
	if !r.IsVM(name) {
		return fmt.Errorf("runtime %q is not a VM runtime this engine has (io.containerd.saxvm* or a Kata shim, io.containerd.kata*)", name)
	}
	r.vm = name
	return nil
}

// VM is --isolation vm's runtime; "" when there is none.
func (r Runtimes) VM() string { return r.vm }

// List is the runtimes by name, for /info.
func (r Runtimes) List() map[string]string {
	m := make(map[string]string, len(r.shims))
	for k, v := range r.shims {
		m[k] = v
	}
	return m
}

// IsVM reports whether runtime name runs containers in VMs.
func (r Runtimes) IsVM(name string) bool {
	if name == "" {
		return false
	}
	shim, ok := r.shims[name]
	return ok && vmShim(shim)
}

// Shim is the containerd shim of a container's stored runtime name; ""
// (made before runtimes were recorded) is runc. An unknown name is an
// error, never a quiet fallback to runc.
func (r Runtimes) Shim(name string) (string, error) {
	if name == "" {
		return runcShim, nil
	}
	shim, ok := r.shims[name]
	if !ok {
		return "", errs.Invalid(fmt.Sprintf("runtime %s is not available on this engine", name))
	}
	return shim, nil
}

// Resolve picks a container's runtime from its --runtime and --isolation:
// the runtime's name (what inspect shows) and its shim. hc must be the
// final HostConfig, its network mode already normalised.
func (r Runtimes) Resolve(hc container.HostConfig) (name, shim string, err error) {
	name = hc.Runtime
	switch iso := strings.ToLower(string(hc.Isolation)); iso {
	case "", "default":
	case "vm":
		if r.vm == "" {
			return "", "", errs.Invalid("isolation vm: this engine has no VM runtime (install sax's containerd-shim-saxvm-v1, or Kata Containers' containerd-shim-kata-v2)")
		}
		if name != "" && !r.IsVM(name) {
			return "", "", errs.Invalid(fmt.Sprintf("isolation vm conflicts with --runtime %s (not a VM runtime)", name))
		}
		if name == "" {
			name = r.vm
		}
	default:
		return "", "", errs.Invalid(fmt.Sprintf("invalid isolation '%s' on linux (sax supports 'default' and 'vm')", iso))
	}
	if name == "" {
		name = DefaultRuntime
	}
	shim, ok := r.shims[name]
	if !ok {
		return "", "", errs.Invalid("unknown or invalid runtime name: " + name)
	}
	if r.IsVM(name) {
		if err := vmCompatible(hc); err != nil {
			return "", "", err
		}
	}
	return name, shim, nil
}

// vmCompatible refuses what a container in its own VM can't share with
// the machine or another container: a network, PIDs, or all devices. The
// exception is a pod's VM (checked in checkJoins): --network and --ipc
// container:SANDBOX join the VM of a sandbox made --ipc shareable.
func vmCompatible(hc container.HostConfig) error {
	bad := func(what string) error {
		return errs.Invalid("a container in its own VM (isolation vm) can't use " + what)
	}
	switch {
	case hc.NetworkMode.IsHost():
		return bad("--network host")
	case hc.PidMode.IsHost() || hc.PidMode.IsContainer():
		return bad("--pid " + string(hc.PidMode))
	case hc.IpcMode.IsHost():
		return bad("--ipc " + string(hc.IpcMode))
	case hc.Privileged:
		return bad("--privileged")
	}
	return nil
}
