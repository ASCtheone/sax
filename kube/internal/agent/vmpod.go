package agent

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

// A micro-VM pod (runtime class saxvm) runs in one VM, as a Kata pod does:
// its sandbox boots the VM (isolation vm, --ipc shareable, the engine's
// pod VM), and its init containers and containers join it with
// --network and --ipc container:SANDBOX, each with its own root. They
// share the VM's network and IPC, and reach each other on localhost.

// ipcShareable makes a VM sandbox a pod's VM, which containers join.
const ipcShareable = "shareable"

// vmSandbox makes the sandbox spec s boot p's VM, sized for p.
func vmSandbox(s ContainerSpec, p *corev1.Pod) ContainerSpec {
	s.Isolation, s.IpcMode = "vm", ipcShareable
	s.NanoCPUs, s.Memory = podVMSize(p)
	return s
}

// vmMember makes the container spec s join its sandbox's VM. Its own
// limits stay in the spec, but the VM's size is the pod's.
func vmMember(s ContainerSpec) ContainerSpec {
	s.Isolation = "vm"
	return s
}

// podVMSize is the VM of pod p: whole vCPUs (as NanoCPUs) and memory
// (bytes), for what its containers ask (limits, else requests) and its
// runtime class's overhead. Zero leaves one to the engine's default VM
// size (/etc/sax/saxvm.json), when the containers ask for none of it.
func podVMSize(p *corev1.Pod) (nanoCPUs, memory int64) {
	cpu := podResource(p, corev1.ResourceCPU)
	if !cpu.IsZero() {
		cpu.Add(p.Spec.Overhead[corev1.ResourceCPU])
		nanoCPUs = (cpu.MilliValue() + 999) / 1000 * 1_000_000_000
	}
	mem := podResource(p, corev1.ResourceMemory)
	if !mem.IsZero() {
		mem.Add(p.Spec.Overhead[corev1.ResourceMemory])
		memory = mem.Value()
	}
	return nanoCPUs, memory
}

// podResource is what p's containers need of name at once, as Kubernetes
// counts it: the containers' sum, with restartable (sidecar) init
// containers, or the largest other init container's, which runs alone.
func podResource(p *corev1.Pod, name corev1.ResourceName) resource.Quantity {
	var sum, initMax resource.Quantity
	for i := range p.Spec.Containers {
		sum.Add(asks(&p.Spec.Containers[i], name))
	}
	for i := range p.Spec.InitContainers {
		c := &p.Spec.InitContainers[i]
		q := asks(c, name)
		if c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways {
			sum.Add(q)
			continue
		}
		if q.Cmp(initMax) > 0 {
			initMax = q
		}
	}
	if initMax.Cmp(sum) > 0 {
		return initMax
	}
	return sum
}

// asks is a container's limit of name, else its request.
func asks(c *corev1.Container, name corev1.ResourceName) resource.Quantity {
	if q, ok := c.Resources.Limits[name]; ok {
		return q.DeepCopy()
	}
	if q, ok := c.Resources.Requests[name]; ok {
		return q.DeepCopy()
	}
	return resource.Quantity{}
}
