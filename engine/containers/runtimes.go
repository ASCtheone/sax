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
// shim. VM names the one --isolation vm uses: a shim that runs each
// container in its own virtual machine (Kata Containers), "" when there is
// none.
type Runtimes struct {
	shims map[string]string
	VM    string
}

// DefaultRuntime is runc, as dockerd's.
const DefaultRuntime = "runc"

var runtimeName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

// DefaultRuntimes is runc alone.
func DefaultRuntimes() Runtimes {
	return Runtimes{shims: map[string]string{DefaultRuntime: "io.containerd.runc.v2"}}
}

// Add registers name for containerd shim type shim (io.containerd.NAME.vN).
func (r *Runtimes) Add(name, shim string) error {
	if !runtimeName.MatchString(name) {
		return fmt.Errorf("runtime name %q: only [a-zA-Z0-9][a-zA-Z0-9_.-] are allowed", name)
	}
	if shim == "" {
		return fmt.Errorf("runtime %s: no shim type", name)
	}
	if name == DefaultRuntime && shim != r.shims[DefaultRuntime] {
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

// List is the runtimes by name, for /info.
func (r Runtimes) List() map[string]string {
	m := make(map[string]string, len(r.shims))
	for k, v := range r.shims {
		m[k] = v
	}
	return m
}

// IsVM reports whether runtime name is the VM runtime.
func (r Runtimes) IsVM(name string) bool { return r.VM != "" && name == r.VM }

// Resolve picks a container's runtime from its --runtime and --isolation:
// the runtime's name (what inspect shows) and its shim.
func (r Runtimes) Resolve(hc container.HostConfig) (name, shim string, err error) {
	name = hc.Runtime
	switch iso := strings.ToLower(string(hc.Isolation)); iso {
	case "", "default":
	case "vm":
		if r.VM == "" {
			return "", "", errs.Invalid("isolation vm: this engine has no VM runtime (install Kata Containers: containerd-shim-kata-v2)")
		}
		if name != "" && name != r.VM {
			return "", "", errs.Invalid(fmt.Sprintf("isolation vm conflicts with --runtime %s (the VM runtime is %s)", name, r.VM))
		}
		name = r.VM
	default:
		return "", "", errs.Invalid(fmt.Sprintf("Invalid isolation: %q - linux only supports 'default' (and sax's 'vm')", iso))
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
// the machine: its network, PIDs, or all of its devices.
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
		return bad("--ipc host")
	case hc.Privileged:
		return bad("--privileged")
	}
	return nil
}
