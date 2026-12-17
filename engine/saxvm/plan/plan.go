// Package plan turns a container's OCI spec into what a saxvm VM needs: the
// host paths to share with the guest, the guest's mounts, and the first
// process.
package plan

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/asc/sax/engine/saxvm/proto"
	specs "github.com/opencontainers/runtime-spec/specs-go"
)

// InitID is the process ID of a container's first process.
const InitID = "init"

// Bind is a host path the shim binds into the shared directory at Rel, for
// the guest to mount at its destination.
type Bind struct {
	Source    string
	Rel       string
	ReadOnly  bool
	Recursive bool // rbind: the source's submounts too
}

// Plan is a container's VM layout.
type Plan struct {
	Binds []Bind
	Setup proto.Setup
	Init  proto.Request
}

// bindFlags are the bind-mount options the guest honours; the rest (rbind,
// propagation) are about the host side and mean nothing in the VM.
var bindFlags = []string{"ro", "nosuid", "nodev", "noexec"}

// Build makes the Plan for spec.
func Build(spec *specs.Spec) (Plan, error) {
	if spec.Root == nil {
		return Plan{}, errors.New("spec has no root")
	}
	if spec.Process == nil || len(spec.Process.Args) == 0 {
		return Plan{}, errors.New("spec has no process to run")
	}
	p := Plan{Setup: proto.Setup{Hostname: spec.Hostname, Readonly: spec.Root.Readonly}}
	if l := spec.Linux; l != nil {
		p.Setup.Masked, p.Setup.ReadonlyPaths, p.Setup.Seccomp = l.MaskedPaths, l.ReadonlyPaths, l.Seccomp
	}
	for _, m := range spec.Mounts {
		if !filepath.IsAbs(m.Destination) {
			return Plan{}, fmt.Errorf("mount destination %q is not absolute", m.Destination)
		}
		if !isBind(m) {
			p.Setup.Mounts = append(p.Setup.Mounts, proto.Mount{Dest: m.Destination, Type: m.Type, Source: m.Source, Options: m.Options})
			continue
		}
		if !filepath.IsAbs(m.Source) {
			return Plan{}, fmt.Errorf("bind source %q is not absolute", m.Source)
		}
		b := Bind{
			Source: m.Source, Rel: fmt.Sprintf("m/%d", len(p.Binds)),
			ReadOnly: slices.Contains(m.Options, "ro"), Recursive: slices.Contains(m.Options, "rbind"),
		}
		p.Binds = append(p.Binds, b)
		var opts []string
		for _, o := range m.Options {
			if slices.Contains(bindFlags, o) {
				opts = append(opts, o)
			}
		}
		p.Setup.Mounts = append(p.Setup.Mounts, proto.Mount{Dest: m.Destination, Source: b.Rel, Bind: true, Options: opts})
	}
	p.Init = request(InitID, spec.Process)
	init, err := initMode(spec)
	if err != nil {
		return Plan{}, err
	}
	p.Setup.Init = init
	return p, p.Setup.Validate()
}

// InitAnnotation picks a container's init mode: "systemd", or "none" for a
// container whose command only looks like an init.
const InitAnnotation = "io.sax.vm.init"

// initCommands are the paths a systemd image's command names; with one of
// them, the container runs in init mode without the annotation.
var initCommands = []string{"/sbin/init", "/usr/sbin/init", "/lib/systemd/systemd", "/usr/lib/systemd/systemd"}

func initMode(spec *specs.Spec) (string, error) {
	switch v, ok := spec.Annotations[InitAnnotation]; {
	case !ok:
	case v == "none":
		return "", nil
	case v == proto.InitSystemd:
		return proto.InitSystemd, nil
	default:
		return "", fmt.Errorf("%s: unknown init %q (systemd or none)", InitAnnotation, v)
	}
	if slices.Contains(initCommands, spec.Process.Args[0]) {
		return proto.InitSystemd, nil
	}
	return "", nil
}

// Request is the proto.Request for an OCI process (the init or an exec).
func Request(id string, proc *specs.Process) proto.Request { return request(id, proc) }

func request(id string, proc *specs.Process) proto.Request {
	r := proto.Request{
		ID: id, Args: proc.Args, Env: proc.Env, Cwd: proc.Cwd,
		UID: proc.User.UID, GID: proc.User.GID, Groups: proc.User.AdditionalGids,
		TTY: proc.Terminal,
	}
	if r.Cwd == "" {
		r.Cwd = "/"
	}
	if c := proc.Capabilities; c != nil {
		r.Caps = &proto.Caps{Bounding: c.Bounding, Effective: c.Effective, Permitted: c.Permitted, Inheritable: c.Inheritable, Ambient: c.Ambient}
	}
	r.NoNewPrivs = proc.NoNewPrivileges
	for _, l := range proc.Rlimits {
		r.Rlimits = append(r.Rlimits, proto.Rlimit{Type: l.Type, Hard: l.Hard, Soft: l.Soft})
	}
	r.Umask = proc.User.Umask
	if proc.Terminal && proc.ConsoleSize != nil {
		r.Size = proto.Size{Rows: uint16(proc.ConsoleSize.Height), Cols: uint16(proc.ConsoleSize.Width)}
	}
	return r
}

func isBind(m specs.Mount) bool {
	return m.Type == "bind" || slices.Contains(m.Options, "bind") || slices.Contains(m.Options, "rbind")
}
