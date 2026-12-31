package agent

import (
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	nodev1 "k8s.io/api/node/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func saxvmPod(name string) *corev1.Pod {
	p := simple(name, "app")
	vm := RuntimeSaxVM
	p.Spec.RuntimeClassName = &vm
	return p
}

func waitingWith(msg string) func(p *corev1.Pod) error {
	return func(p *corev1.Pod) error {
		cs := p.Status.ContainerStatuses
		if len(cs) == 0 || cs[0].State.Waiting == nil || !strings.Contains(cs[0].State.Waiting.Message, msg) {
			return fmt.Errorf("%+v", cs)
		}
		return nil
	}
}

func TestMicroVMPod(t *testing.T) {
	e := startWith(t, func(e *env) { e.engine.vm = true })
	n, err := e.client.CoreV1().Nodes().Get(e.ctx, node, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if n.Labels[RuntimeLabelPrefix+RuntimeSaxVM] != "true" || n.Status.Capacity.Name(MicroVMResource, "").Value() != 32 {
		t.Fatalf("node %v %v", n.Labels, n.Status.Capacity)
	}
	p := saxvmPod("micro")
	p.Spec.InitContainers = []corev1.Container{{Name: "init", Image: "ok"}}
	p.Spec.Containers[0].Ports = []corev1.ContainerPort{{ContainerPort: 80, HostPort: 8080, Protocol: corev1.ProtocolTCP}}
	created := e.create(p)
	if created.Spec.Overhead.Name(MicroVMResource, "").Value() != 1 {
		t.Errorf("overhead %v", created.Spec.Overhead)
	}
	got := e.waitPod("micro", "running and ready", func(p *corev1.Pod) error {
		if err := phase(corev1.PodRunning)(p); err != nil {
			return err
		}
		return ready(p)
	})
	// one VM: the sandbox's, which the containers join
	sbs := e.engine.running(sandboxName)
	if len(sbs) != 1 {
		t.Fatalf("sandboxes %v", sbs)
	}
	sb := sbs[0]
	if sb.Isolation != "vm" || sb.IpcMode != ipcShareable || sb.Hostname != "micro" || len(sb.Ports) != 1 || sb.Ports[0].HostPort != 8080 {
		t.Errorf("sandbox %+v", sb)
	}
	specs := e.engine.running("c0")
	if len(specs) != 1 {
		t.Fatalf("running %v", specs)
	}
	s := specs[0]
	if s.Isolation != "vm" || !strings.HasPrefix(s.NetworkMode, "container:") || s.IpcMode != s.NetworkMode || len(s.Ports) != 0 {
		t.Errorf("spec %+v", s)
	}
	if got.Status.PodIP == "" {
		t.Errorf("no pod IP: %+v", got.Status)
	}
	for _, c := range got.Status.Conditions {
		if c.Type == corev1.PodReadyToStartContainers && c.Status != corev1.ConditionTrue {
			t.Errorf("condition %+v", c)
		}
	}
	// a crash restarts the container in the same VM
	e.engine.crash("c0", 1)
	e.waitPod("micro", "restarted", func(p *corev1.Pod) error {
		if cs := p.Status.ContainerStatuses[0]; cs.RestartCount != 1 || cs.State.Running == nil {
			return fmt.Errorf("%+v", cs)
		}
		return nil
	})
}

func TestMicroVMUnavailable(t *testing.T) {
	e := startWith(t, func(e *env) {
		// a node that offered micro-VMs before, and doesn't now
		if _, err := e.client.CoreV1().Nodes().Create(e.ctx, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: node,
			Labels: map[string]string{RuntimeLabelPrefix + RuntimeSaxVM: "true"}}}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := e.client.NodeV1().RuntimeClasses().Create(e.ctx, &nodev1.RuntimeClass{ObjectMeta: metav1.ObjectMeta{Name: "pre"}, Handler: RuntimeTestHandler}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := e.client.NodeV1().RuntimeClasses().Create(e.ctx, &nodev1.RuntimeClass{ObjectMeta: metav1.ObjectMeta{Name: "gvisor"}, Handler: "runsc"}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	})
	e.eventually("the agent updates its node", func() error {
		n, err := e.client.CoreV1().Nodes().Get(e.ctx, node, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if n.Labels[corev1.LabelHostname] != node || len(n.Status.Capacity) == 0 {
			return fmt.Errorf("not yet: %v %v", n.Labels, n.Status.Capacity)
		}
		if _, ok := n.Labels[RuntimeLabelPrefix+RuntimeSaxVM]; ok {
			return fmt.Errorf("the saxvm label stayed: %v", n.Labels)
		}
		if _, ok := n.Status.Capacity[MicroVMResource]; ok {
			return fmt.Errorf("micro-VM capacity without a VM runtime: %v", n.Status.Capacity)
		}
		return nil
	})
	e.create(saxvmPod("novm"))
	e.waitPod("novm", "waiting for a VM runtime", waitingWith("no micro-VM runtime"))
	other := simple("gv", "app")
	gv := "gvisor"
	other.Spec.RuntimeClassName = &gv
	e.create(other)
	e.waitPod("gv", "waiting for its handler", waitingWith(`runtime handler "runsc" isn't supported`))
	// test-handler is runc by another name
	pre := simple("pre", "app")
	preName := "pre"
	pre.Spec.RuntimeClassName = &preName
	e.create(pre)
	e.waitPod("pre", "running", phase(corev1.PodRunning))
}

func TestMaxMicroVMs(t *testing.T) {
	a := &Agent{}
	if got := a.maxMicroVMs(EngineInfo{Memory: 100 << 20}); got != 1 {
		t.Errorf("small: %d", got)
	}
	if got := a.maxMicroVMs(EngineInfo{Memory: 1 << 40}); got != maxPods {
		t.Errorf("large: %d", got)
	}
	a.opts.MaxMicroVMs = 3
	if got := a.maxMicroVMs(EngineInfo{Memory: 1 << 40}); got != 3 {
		t.Errorf("set: %d", got)
	}
	if !vmShim("io.containerd.kata.v2") || !vmShim("io.containerd.saxvm.v1") || vmShim("io.containerd.runc.v2") {
		t.Error("vmShim")
	}
}
