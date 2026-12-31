package plan

import (
	"path"
	"strings"

	specs "github.com/opencontainers/runtime-spec/specs-go"

	"github.com/asc/sax/engine/saxvm/proto"
)

// SandboxAnnotation names a container's pod VM: the sax engine sets it to
// the sandbox's ID on the sandbox (which boots the VM) and on every
// container that joins it (--isolation vm --network container:SANDBOX).
// The shim manager runs all of them in one shim, and so one VM.
const SandboxAnnotation = "dev.sax.vm.sandbox"

// Role is a container's place in a pod VM.
type Role int

const (
	// Alone: a VM of its own (isolation vm without a pod)
	Alone Role = iota
	// Sandbox: it boots the pod's VM, which others join
	Sandbox
	// Member: it joins its sandbox's VM
	Member
)

// RoleOf is container id's role, and its sandbox's ID if it has one.
func RoleOf(spec *specs.Spec, id string) (Role, string) {
	sb := strings.TrimSpace(spec.Annotations[SandboxAnnotation])
	switch {
	case sb == "":
		return Alone, ""
	case sb == id:
		return Sandbox, sb
	}
	return Member, sb
}

// ForMember moves p's binds under dir, a member's directory in the
// shared directory (proto.MemberDir), and drops what the sandbox owns in
// a pod: the hostname. The member's root is at dir/rootfs.
func (p Plan) ForMember(dir string) Plan {
	out := Plan{Init: p.Init, Setup: p.Setup}
	out.Setup.Hostname = ""
	out.Setup.Mounts = make([]proto.Mount, len(p.Setup.Mounts))
	moved := map[string]string{}
	for _, b := range p.Binds {
		nb := b
		nb.Rel = path.Join(dir, b.Rel)
		moved[b.Rel] = nb.Rel
		out.Binds = append(out.Binds, nb)
	}
	for i, m := range p.Setup.Mounts {
		if m.Bind {
			m.Source = moved[m.Source]
		}
		out.Setup.Mounts[i] = m
	}
	return out
}
