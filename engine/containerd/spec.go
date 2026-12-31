package containerd

import (
	"context"
	"fmt"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/containerd/containerd/v2/core/containers"
	"github.com/containerd/containerd/v2/pkg/oci"
	specs "github.com/opencontainers/runtime-spec/specs-go"

	saxc "github.com/asc/sax/engine/containers"
)

// specOpts turns a resolved CreateSpec into OCI spec options, applied
// after the image's own config.
func specOpts(s saxc.CreateSpec) []oci.SpecOpts {
	cwd := s.WorkingDir
	if cwd == "" {
		cwd = "/"
	}
	opts := []oci.SpecOpts{
		oci.WithoutRunMount, // dockerd mounts nothing on /run; images ship files there
		oci.WithProcessArgs(append([]string{s.Path}, s.Args...)...),
		oci.WithEnv(s.Env),
		oci.WithProcessCwd(cwd),
		oci.WithHostname(s.Hostname),
	}
	if s.Domainname != "" {
		opts = append(opts, oci.WithDomainname(s.Domainname))
	}
	if s.User != "" {
		opts = append(opts, oci.WithUser(s.User), oci.WithAdditionalGIDs(s.User))
	}
	if s.TTY {
		opts = append(opts, oci.WithTTY)
	}
	if s.ReadOnly {
		opts = append(opts, oci.WithRootFSReadonly())
	}
	switch {
	case s.HostNetwork:
		opts = append(opts, oci.WithHostNamespace(specs.NetworkNamespace), oci.WithHostHostsFile, oci.WithHostResolvconf)
	case s.NetNS != "":
		opts = append(opts, oci.WithLinuxNamespace(specs.LinuxNamespace{Type: specs.NetworkNamespace, Path: s.NetNS}))
	}
	if s.HostPID {
		opts = append(opts, oci.WithHostNamespace(specs.PIDNamespace))
	}
	if !s.HostCgroupns { // dockerd's default on cgroup v2: a private cgroup namespace
		opts = append(opts, oci.WithLinuxNamespace(specs.LinuxNamespace{Type: specs.CgroupNamespace}))
	}
	if m := append(append(etcMounts(s), cgroupMount(s)), userMounts(s)...); len(m) > 0 {
		sort.SliceStable(m, func(i, j int) bool { return depth(m[i].Destination) < depth(m[j].Destination) })
		opts = append(opts, oci.WithMounts(m)) // parents first
	}
	if s.Privileged {
		opts = append(opts, oci.WithPrivileged, oci.WithAllDevicesAllowed, oci.WithHostDevices)
	}
	opts = append(opts, withResources(s.Resources))
	if len(s.Sysctls) > 0 {
		opts = append(opts, withSysctls(s.Sysctls))
	}
	if len(s.GroupAdd) > 0 {
		opts = append(opts, withGroupAdd(s.GroupAdd))
	}
	if s.VMSandbox != "" { // the VM runtime runs a pod's containers in one VM
		opts = append(opts, oci.WithAnnotations(map[string]string{saxc.VMSandboxAnnotation: s.VMSandbox}))
	}
	opts = append(opts, capOpts(s.CapAdd, s.CapDrop)...)
	// after the capabilities: the default seccomp profile allows the
	// syscalls of the capabilities the container has
	sec, err := securityOpts(s)
	if err != nil {
		return append(opts, failOpt(err))
	}
	return append(opts, sec...)
}

// withSysctls sets the container's namespaced kernel parameters, which
// the runtime writes once in its namespaces (--sysctl).
func withSysctls(sysctls map[string]string) oci.SpecOpts {
	return func(_ context.Context, _ oci.Client, _ *containers.Container, s *specs.Spec) error {
		if s.Linux == nil {
			s.Linux = &specs.Linux{}
		}
		if s.Linux.Sysctl == nil {
			s.Linux.Sysctl = map[string]string{}
		}
		for k, v := range sysctls {
			s.Linux.Sysctl[k] = v
		}
		return nil
	}
}

// withGroupAdd adds the process's supplementary groups (--group-add):
// numeric IDs; a name is refused, as the image's /etc/group isn't read.
func withGroupAdd(groups []string) oci.SpecOpts {
	return func(_ context.Context, _ oci.Client, _ *containers.Container, s *specs.Spec) error {
		if s.Process == nil {
			s.Process = &specs.Process{}
		}
		for _, g := range groups {
			gid, err := strconv.ParseUint(g, 10, 32)
			if err != nil {
				return fmt.Errorf("group-add %q: only numeric groups are supported", g)
			}
			if !slices.Contains(s.Process.User.AdditionalGids, uint32(gid)) {
				s.Process.User.AdditionalGids = append(s.Process.User.AdditionalGids, uint32(gid))
			}
		}
		return nil
	}
}

// failOpt fails creating the spec with err.
func failOpt(err error) oci.SpecOpts {
	return func(context.Context, oci.Client, *containers.Container, *specs.Spec) error { return err }
}

// etcMounts bind-mounts the engine's generated /etc files, as Docker
// does, unless the user mounts something there.
func etcMounts(s saxc.CreateSpec) []specs.Mount {
	user := map[string]bool{}
	for _, m := range s.Mounts {
		user[m.Destination] = true
	}
	var out []specs.Mount
	for _, f := range []struct{ dst, src string }{{"/etc/hosts", s.HostsFile}, {"/etc/resolv.conf", s.ResolvFile}, {"/etc/hostname", s.HostnameFile}} {
		if f.src != "" && !s.HostNetwork && !user[f.dst] {
			out = append(out, specs.Mount{Destination: f.dst, Type: "bind", Source: f.src, Options: []string{"rbind", "rprivate", "rw"}})
		}
	}
	return out
}

// cgroupMount is dockerd's /sys/fs/cgroup: the container's own cgroup
// (its namespace's root), read-only unless privileged.
func cgroupMount(s saxc.CreateSpec) specs.Mount {
	mode := "ro"
	if s.Privileged || s.Security.WritableCgroups {
		mode = "rw"
	}
	return specs.Mount{Destination: "/sys/fs/cgroup", Type: "cgroup", Source: "cgroup", Options: []string{mode, "nosuid", "noexec", "nodev"}}
}

// userMounts are the container's -v, --mount and --tmpfs mounts.
func userMounts(s saxc.CreateSpec) []specs.Mount {
	out := make([]specs.Mount, 0, len(s.Mounts))
	for _, m := range s.Mounts {
		out = append(out, specs.Mount{Destination: m.Destination, Type: m.Type, Source: m.Source, Options: m.Options})
	}
	return out
}

func depth(p string) int { return strings.Count(path.Clean(p), "/") }

// capOpts maps docker's --cap-add/--cap-drop (NET_ADMIN, CAP_NET_ADMIN,
// ALL) to spec options.
func capOpts(add, drop []string) []oci.SpecOpts {
	var opts []oci.SpecOpts
	if hasAll(drop) {
		opts = append(opts, oci.WithCapabilities(nil))
	} else if d := capNames(drop); len(d) > 0 {
		opts = append(opts, oci.WithDroppedCapabilities(d))
	}
	if hasAll(add) {
		opts = append(opts, oci.WithAllKnownCapabilities)
	} else if a := capNames(add); len(a) > 0 {
		opts = append(opts, oci.WithAddedCapabilities(a))
	}
	return opts
}

func hasAll(caps []string) bool {
	for _, c := range caps {
		if strings.EqualFold(c, "ALL") {
			return true
		}
	}
	return false
}

func capNames(caps []string) []string {
	out := make([]string, 0, len(caps))
	for _, c := range caps {
		c = strings.ToUpper(c)
		if !strings.HasPrefix(c, "CAP_") {
			c = "CAP_" + c
		}
		out = append(out, c)
	}
	return out
}
