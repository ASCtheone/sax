package containers

import (
	"fmt"

	"github.com/moby/moby/api/types/container"

	"github.com/asc/sax/engine/errs"
)

// A pod's VM (sax's extension of Docker's API, as Kubernetes' pod sandbox
// VMs): a VM container made --ipc shareable is a sandbox whose VM other
// VM containers join with --network container:SANDBOX (and --ipc
// container:SANDBOX). They run in the sandbox's VM, each with its own
// root, sharing its network and IPC. The engine marks both in their OCI
// spec (VMSandboxAnnotation), and the VM runtime groups them.

// VMSandboxAnnotation names a VM container's pod sandbox in its OCI spec:
// its own ID on the sandbox, the sandbox's on a member. saxvm reads it
// (engine/saxvm/plan.SandboxAnnotation).
const VMSandboxAnnotation = "dev.sax.vm.sandbox"

// podSandbox is the sandbox whose VM a VM container joins ("" if it
// runs in a VM of its own); joining anything else is refused.
func (m *Manager) podSandbox(hc container.HostConfig) (string, error) {
	net, ipc := netTarget(hc), ipcTarget(hc)
	if net == "" && ipc == "" {
		return "", nil
	}
	if net == "" {
		return "", errs.Invalid("a container in a pod's VM joins its network: --network container:SANDBOX with --ipc container:SANDBOX")
	}
	t, err := m.store.Get(net)
	if err != nil {
		return "", err
	}
	if ipc != "" {
		it, err := m.store.Get(ipc)
		if err != nil {
			return "", err
		}
		if it.ID != t.ID {
			return "", errs.Invalid("a container in a pod's VM joins one sandbox: --network and --ipc name different containers")
		}
	}
	if !m.runtimes.IsVM(t.HostConfig.Runtime) || !t.HostConfig.IpcMode.IsShareable() {
		return "", errs.Invalid(fmt.Sprintf("can't join container %.12s: a container in a VM (isolation vm) joins only a pod's VM, a VM container made --ipc shareable", t.ID))
	}
	return t.ID, nil
}

// vmSandbox is the pod sandbox a VM container's spec names: its own ID
// for a sandbox, its sandbox's for a member, "" for neither.
func (m *Manager) vmSandbox(r Record) string {
	if !m.runtimes.IsVM(r.HostConfig.Runtime) {
		return ""
	}
	if r.HostConfig.IpcMode.IsShareable() {
		return r.ID
	}
	sb, err := m.podSandbox(r.HostConfig)
	if err != nil {
		return ""
	}
	return sb
}
