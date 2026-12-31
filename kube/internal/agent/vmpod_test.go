package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/client-go/tools/remotecommand"
	utilexec "k8s.io/utils/exec"

	"github.com/asc/sax/kube/internal/testcluster"
)

func res(limits, requests corev1.ResourceList) corev1.ResourceRequirements {
	return corev1.ResourceRequirements{Limits: limits, Requests: requests}
}

func rl(cpu, mem string) corev1.ResourceList {
	l := corev1.ResourceList{}
	if cpu != "" {
		l[corev1.ResourceCPU] = resource.MustParse(cpu)
	}
	if mem != "" {
		l[corev1.ResourceMemory] = resource.MustParse(mem)
	}
	return l
}

func TestPodVMSize(t *testing.T) {
	always := corev1.ContainerRestartPolicyAlways
	overhead := rl("50m", "64Mi")
	for name, tc := range map[string]struct {
		containers, inits []corev1.Container
		overhead          corev1.ResourceList
		cpus              int64 // whole vCPUs
		memMiB            int64
	}{
		"nothing asked: the engine's default": {
			containers: []corev1.Container{{Name: "a"}}, overhead: overhead,
		},
		"limits summed, with the overhead, CPUs rounded up": {
			containers: []corev1.Container{
				{Name: "a", Resources: res(rl("500m", "256Mi"), nil)},
				{Name: "b", Resources: res(rl("1", "128Mi"), nil)},
			},
			overhead: overhead, cpus: 2, memMiB: 256 + 128 + 64,
		},
		"requests where there is no limit": {
			containers: []corev1.Container{
				{Name: "a", Resources: res(rl("", "512Mi"), rl("250m", "128Mi"))},
				{Name: "b", Resources: res(nil, rl("250m", ""))},
			},
			cpus: 1, memMiB: 512,
		},
		"memory only: CPUs stay the engine's": {
			containers: []corev1.Container{{Name: "a", Resources: res(rl("", "1Gi"), nil)}},
			overhead:   overhead, memMiB: 1024 + 64,
		},
		"a bigger init container runs alone": {
			containers: []corev1.Container{{Name: "a", Resources: res(rl("1", "256Mi"), nil)}},
			inits:      []corev1.Container{{Name: "i", Resources: res(rl("3", "128Mi"), nil)}},
			cpus:       3, memMiB: 256,
		},
		"a sidecar init container runs alongside": {
			containers: []corev1.Container{{Name: "a", Resources: res(rl("1", "256Mi"), nil)}},
			inits:      []corev1.Container{{Name: "s", RestartPolicy: &always, Resources: res(rl("1", "256Mi"), nil)}},
			cpus:       2, memMiB: 512,
		},
	} {
		p := &corev1.Pod{Spec: corev1.PodSpec{Containers: tc.containers, InitContainers: tc.inits, Overhead: tc.overhead}}
		cpus, mem := podVMSize(p)
		if cpus != tc.cpus*1_000_000_000 || mem != tc.memMiB<<20 {
			t.Errorf("%s: %d nanoCPUs, %d MiB; want %d CPUs, %d MiB", name, cpus, mem>>20, tc.cpus, tc.memMiB)
		}
	}
}

func TestVMSpecs(t *testing.T) {
	p := &corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "a", Resources: res(rl("1500m", "100Mi"), nil)}}}}
	sb := vmSandbox(ContainerSpec{Image: PauseImage, NetworkMode: "pods"}, p)
	if sb.Isolation != "vm" || sb.IpcMode != ipcShareable || sb.NanoCPUs != 2_000_000_000 || sb.Memory != 100<<20 || sb.NetworkMode != "pods" {
		t.Fatalf("sandbox %+v", sb)
	}
	m := vmMember(ContainerSpec{NetworkMode: "container:x", IpcMode: "container:x", Resources: Resources{Memory: 5}})
	if m.Isolation != "vm" || m.NetworkMode != "container:x" || m.IpcMode != "container:x" || m.Memory != 5 {
		t.Fatalf("member %+v", m)
	}
}

// A 2-container VM pod: one VM, sized for both; logs and exec reach each
// container; a VM that stops brings the pod back in a new one.
func TestMicroVMPodTwoContainers(t *testing.T) {
	engine := newFakeEngine()
	engine.vm = true
	e, c, _ := startStreamingOn(t, engine, nil)
	p := simple("duo", "app", "side")
	vm := RuntimeSaxVM
	p.Spec.RuntimeClassName = &vm
	p.Spec.InitContainers = []corev1.Container{{Name: "init", Image: "ok"}}
	p.Spec.Containers[0].Resources = res(rl("1", "256Mi"), nil)
	p.Spec.Containers[1].Resources = res(rl("500m", "128Mi"), nil)
	e.create(p)
	e.waitPod("duo", "running", phase(corev1.PodRunning))
	sbs := e.engine.running(sandboxName)
	if len(sbs) != 1 {
		t.Fatalf("sandboxes %d", len(sbs))
	}
	// 1.5 CPUs and 384Mi, with saxvm's overhead (50m, 64Mi)
	if sbs[0].NanoCPUs != 2_000_000_000 || sbs[0].Memory != 448<<20 {
		t.Errorf("VM %d nanoCPUs, %d MiB", sbs[0].NanoCPUs, sbs[0].Memory>>20)
	}
	sbID := e.sandboxID()
	for _, name := range []string{"c0", "c1"} {
		specs := e.engine.running(name)
		if len(specs) != 1 || specs[0].NetworkMode != "container:"+sbID || specs[0].Isolation != "vm" {
			t.Fatalf("%s: %+v", name, specs)
		}
	}
	for name, want := range map[string]string{"c0": "started app\n", "c1": "started side\n", "init": "started ok\n"} {
		got, err := e.logs("duo", &corev1.PodLogOptions{Container: name})
		if err != nil || !strings.HasPrefix(got, want) {
			t.Errorf("logs of %s: %q %v", name, got, err)
		}
	}
	e.engine.setExec("c1", 4)
	for name, code := range map[string]int{"c0": 0, "c1": 4} {
		if got := execExit(t, e, c, "duo", name); got != code {
			t.Errorf("exec in %s: exit %d, want %d", name, got, code)
		}
	}
	// the VM stops: every container starts again, in a new VM
	e.engine.crash(sandboxName, 137)
	e.eventually("a new VM", func() error {
		if id := e.sandboxID(); id == sbID || id == "" {
			return fmt.Errorf("sandbox %q", id)
		}
		if n := len(e.engine.running("c0")) + len(e.engine.running("c1")); n != 2 {
			return fmt.Errorf("%d containers", n)
		}
		return nil
	})
}

// sandboxID is the running sandbox's engine ID ("" if none).
func (e *env) sandboxID() string {
	e.engine.mu.Lock()
	defer e.engine.mu.Unlock()
	for id, c := range e.engine.containers {
		if c.state.Labels[containerLabel] == sandboxName && c.state.Running {
			return id
		}
	}
	return ""
}

// execExit runs a command in one of pod's containers, as kubectl exec -c
// does, and is its exit code.
func execExit(t *testing.T, e *env, c *testcluster.Cluster, pod, container string) int {
	t.Helper()
	req := execURL(c, pod, &corev1.PodExecOptions{Container: container, Command: []string{"true"}, Stdout: true})
	ex, err := remotecommand.NewWebSocketExecutor(c.Config, "GET", req.URL.String())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(e.ctx, 10*time.Second)
	defer cancel()
	err = ex.StreamWithContext(ctx, remotecommand.StreamOptions{Stdout: io.Discard})
	var exit utilexec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitStatus()
	}
	if err != nil {
		t.Fatal(err)
	}
	return 0
}
