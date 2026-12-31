package agent

import (
	"context"
	"net"
	"runtime"
	"strings"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// leaseDuration is how long a node's heartbeat lasts.
const leaseDuration = 40

// maxPods is how many pods a node takes.
const maxPods = 110

// microVMMemory is the memory a node sets aside per micro-VM, to count
// how many it can run.
const microVMMemory = 256 << 20

// The runtime handlers the agent runs pods with, and how a node says it
// offers one (as the scheduler reads it), and its micro-VM capacity.
const (
	RuntimeRunc  = "runc"
	RuntimeSaxVM = "saxvm"
	// RuntimeTestHandler is runc by another name: Kubernetes' conformance
	// suite runs pods with it, as kind's and CI's containerd configure it
	RuntimeTestHandler                     = "test-handler"
	RuntimeLabelPrefix                     = "runtime.k.sax.dev/"
	MicroVMResource    corev1.ResourceName = "k.sax.dev/micro-vm"
)

// nodeStatus is the node's status: its machine, from the engine, and
// whether the engine answers.
func (a *Agent) nodeStatus(info EngineInfo, engineErr error, old *corev1.NodeStatus) corev1.NodeStatus {
	now := metav1.NewTime(a.now().Truncate(time.Second))
	res := corev1.ResourceList{
		corev1.ResourceCPU:    *resource.NewQuantity(info.CPUs, resource.DecimalSI),
		corev1.ResourceMemory: *resource.NewQuantity(info.Memory, resource.BinarySI),
		corev1.ResourcePods:   *resource.NewQuantity(maxPods, resource.DecimalSI),
	}
	if info.VM {
		res[MicroVMResource] = *resource.NewQuantity(a.maxMicroVMs(info), resource.DecimalSI)
	}
	alloc := res.DeepCopy()
	a.alloc.Store(&alloc)
	st := corev1.NodeStatus{
		Capacity: res, Allocatable: res.DeepCopy(),
		NodeInfo: corev1.NodeSystemInfo{
			KubeletVersion: a.opts.Version, ContainerRuntimeVersion: "sax-engine://" + info.Version,
			OSImage: info.OSImage, KernelVersion: info.Kernel, OperatingSystem: orString(info.OS, "linux"),
			Architecture: archOf(info.Arch),
		},
		Addresses:       []corev1.NodeAddress{{Type: corev1.NodeHostName, Address: a.opts.NodeName}},
		DaemonEndpoints: corev1.NodeDaemonEndpoints{KubeletEndpoint: corev1.DaemonEndpoint{Port: a.port}},
	}
	if ip := a.hostIP(); ip != "" {
		st.Addresses = append([]corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: ip}}, st.Addresses...)
	}
	ready := corev1.NodeCondition{Type: corev1.NodeReady, Status: corev1.ConditionTrue, Reason: "KubeletReady",
		Message: "saxlet is posting ready status", LastHeartbeatTime: now, LastTransitionTime: now}
	if engineErr != nil {
		ready.Status, ready.Reason, ready.Message = corev1.ConditionFalse, "ContainerRuntimeDown", "the sax engine doesn't answer: "+engineErr.Error()
	}
	st.Conditions = []corev1.NodeCondition{ready}
	for _, t := range []corev1.NodeConditionType{corev1.NodeMemoryPressure, corev1.NodeDiskPressure, corev1.NodePIDPressure} {
		st.Conditions = append(st.Conditions, corev1.NodeCondition{Type: t, Status: corev1.ConditionFalse, Reason: "KubeletHas" + noPressure[t],
			LastHeartbeatTime: now, LastTransitionTime: now})
	}
	if old != nil { // keep transition times of conditions that didn't change
		for i := range st.Conditions {
			for _, o := range old.Conditions {
				if o.Type == st.Conditions[i].Type && o.Status == st.Conditions[i].Status {
					st.Conditions[i].LastTransitionTime = o.LastTransitionTime
				}
			}
		}
	}
	return st
}

var noPressure = map[corev1.NodeConditionType]string{
	corev1.NodeMemoryPressure: "SufficientMemory", corev1.NodeDiskPressure: "NoDiskPressure", corev1.NodePIDPressure: "SufficientPID",
}

func orString(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// archOf is the engine's architecture as Kubernetes names it.
func archOf(a string) string {
	switch a {
	case "x86_64", "":
		if a == "" {
			return runtime.GOARCH
		}
		return "amd64"
	case "aarch64":
		return "arm64"
	}
	return a
}

// maxMicroVMs is how many micro-VMs the node runs at once.
func (a *Agent) maxMicroVMs(info EngineInfo) int64 {
	if a.opts.MaxMicroVMs > 0 {
		return a.opts.MaxMicroVMs
	}
	return min(max(info.Memory/microVMMemory, 1), maxPods)
}

// nodeLabels are the labels Kubernetes puts on a node, and the runtime
// classes it offers, and the operator's.
func (a *Agent) nodeLabels(info EngineInfo) map[string]string {
	l := map[string]string{
		corev1.LabelHostname: a.opts.NodeName, corev1.LabelOSStable: orString(info.OS, "linux"),
		corev1.LabelArchStable: archOf(info.Arch),
	}
	if info.VM {
		l[RuntimeLabelPrefix+RuntimeSaxVM] = "true"
	}
	for k, v := range a.opts.Labels {
		if lockedLabel(k, nil) {
			a.logf("label %s: only the cluster's admins set it on nodes; left out", k)
			continue
		}
		l[k] = v
	}
	return l
}

// register creates the node, or brings its labels and status up to date.
func (a *Agent) register(ctx context.Context, info EngineInfo) error {
	nodes := a.client.CoreV1().Nodes()
	n, err := nodes.Get(ctx, a.opts.NodeName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		n = &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: a.opts.NodeName, Labels: a.nodeLabels(info)},
			Status: a.nodeStatus(info, nil, nil)}
		if _, err = nodes.Create(ctx, n, metav1.CreateOptions{}); err == nil {
			a.started(nil, n.Status)
		}
		return err
	}
	if err != nil {
		return err
	}
	a.started(&n.Status, n.Status) // its readiness changes below, if it does
	if n.Labels == nil {
		n.Labels = map[string]string{}
	}
	changed := false
	labels := a.nodeLabels(info)
	for k, v := range labels {
		if lockedLabel(k, n.Labels) {
			continue // NodeRestriction refuses a node's change to it
		}
		if n.Labels[k] != v {
			n.Labels[k], changed = v, true
		}
	}
	if _, ok := labels[RuntimeLabelPrefix+RuntimeSaxVM]; !ok && n.Labels[RuntimeLabelPrefix+RuntimeSaxVM] != "" {
		delete(n.Labels, RuntimeLabelPrefix+RuntimeSaxVM) // its VM runtime is gone
		changed = true
	}
	if changed {
		if n, err = nodes.Update(ctx, n, metav1.UpdateOptions{}); err != nil {
			return err
		}
	}
	return a.updateNodeStatus(ctx, info, nil)
}

// lockedLabel is whether a node may not change label k of a node with
// labels have: its hostname, once set, and the node-restriction ones.
func lockedLabel(k string, have map[string]string) bool {
	if _, set := have[k]; set && k == corev1.LabelHostname {
		return true
	}
	domain, _, ok := strings.Cut(k, "/")
	return ok && (domain == nodeRestrictionDomain || strings.HasSuffix(domain, "."+nodeRestrictionDomain))
}

// nodeRestrictionDomain is the labels only the admins set on nodes.
const nodeRestrictionDomain = "node-restriction.kubernetes.io"

// updateNodeStatus writes the node's status.
func (a *Agent) updateNodeStatus(ctx context.Context, info EngineInfo, engineErr error) error {
	nodes := a.client.CoreV1().Nodes()
	n, err := nodes.Get(ctx, a.opts.NodeName, metav1.GetOptions{})
	if err != nil {
		return err
	}
	st := a.nodeStatus(info, engineErr, &n.Status)
	if apiequality.Semantic.DeepEqual(st, n.Status) {
		return nil
	}
	old := n.Status
	n.Status = st
	if _, err = nodes.UpdateStatus(ctx, n, metav1.UpdateOptions{}); err != nil {
		return err
	}
	a.readyChanged(&old, st)
	return nil
}

// renewLease is the node's heartbeat: its Lease in kube-node-lease.
func (a *Agent) renewLease(ctx context.Context) error {
	leases := a.client.CoordinationV1().Leases(corev1.NamespaceNodeLease)
	now := metav1.NewMicroTime(a.now())
	l, err := leases.Get(ctx, a.opts.NodeName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		d := int32(leaseDuration)
		id := a.opts.NodeName
		l = &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{Name: a.opts.NodeName, Namespace: corev1.NamespaceNodeLease},
			Spec: coordinationv1.LeaseSpec{HolderIdentity: &id, LeaseDurationSeconds: &d, RenewTime: &now}}
		if n, err := a.client.CoreV1().Nodes().Get(ctx, a.opts.NodeName, metav1.GetOptions{}); err == nil {
			l.OwnerReferences = []metav1.OwnerReference{{APIVersion: "v1", Kind: "Node", Name: n.Name, UID: n.UID}}
		}
		_, err = leases.Create(ctx, l, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	l.Spec.RenewTime = &now
	_, err = leases.Update(ctx, l, metav1.UpdateOptions{})
	return err
}

// heartbeat renews the lease every period and writes the node's status
// every statusEvery, or as soon as the engine stops or starts answering.
func (a *Agent) heartbeat(ctx context.Context, info EngineInfo) {
	t := time.NewTicker(a.opts.HeartbeatPeriod)
	defer t.Stop()
	var lastStatus time.Time
	var wasDown bool
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := a.renewLease(ctx); err != nil && ctx.Err() == nil {
			a.logf("renew the node's lease: %v", err)
		}
		cur, err := a.engine.Info(ctx)
		down := err != nil
		if !down {
			info = cur
		}
		if down != wasDown || a.now().Sub(lastStatus) >= a.opts.StatusPeriod {
			if err := a.updateNodeStatus(ctx, info, err); err != nil && ctx.Err() == nil {
				a.logf("update the node's status: %v", err)
				continue
			}
			lastStatus, wasDown = a.now(), down
		}
	}
}

// primaryIP is this machine's address toward the outside: the source of
// a route to a public address (nothing is sent).
// PrimaryIP is the address of the machine's default route.
func PrimaryIP() string { return primaryIP() }

func primaryIP() string {
	c, err := net.Dial("udp", "192.0.2.1:9") // TEST-NET-1: never answered
	if err != nil {
		return ""
	}
	defer c.Close()
	if a, ok := c.LocalAddr().(*net.UDPAddr); ok {
		return a.IP.String()
	}
	return ""
}
