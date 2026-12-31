package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/asc/sax/kube/internal/testcluster"
)

const node = "node-1"

type env struct {
	t      *testing.T
	ctx    context.Context
	client kubernetes.Interface
	engine *fakeEngine
	podNet HostNetwork // the agent's, if set up
	// dataDir and resolvConf are the agent's files
	dataDir, resolvConf string
	// options, if set, changes the agent's options
	options func(*Options)
	agent   *Agent
}

func start(t *testing.T) *env {
	t.Helper()
	return startWith(t, nil)
}

// startWith runs an agent after setup has set the engine (and cluster) up.
func startWith(t *testing.T, setup func(*env)) *env {
	t.Helper()
	e := &env{t: t, client: testcluster.Start(t), engine: newFakeEngine(), ctx: context.Background()}
	e.engine.images[PauseImage] = true
	e.dataDir = t.TempDir()
	t.Cleanup(func() { unmountAll(t, e.dataDir) }) // after the agent stops
	e.resolvConf = filepath.Join(e.dataDir, "host-resolv.conf")
	if err := os.WriteFile(e.resolvConf, []byte("nameserver 127.0.0.53\nnameserver 192.0.2.53\nsearch corp.example.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if setup != nil {
		setup(e)
	}
	ctx, cancel := context.WithCancel(context.Background())
	e.ctx = ctx
	done := make(chan error, 1)
	o := Options{NodeName: node, NodeIP: "192.0.2.10", Version: "v1.37.0-sax.test",
		SyncPeriod: 20 * time.Millisecond, HeartbeatPeriod: 50 * time.Millisecond, StatusPeriod: 100 * time.Millisecond,
		BackoffBase: 50 * time.Millisecond, Logf: t.Logf, PodNetwork: e.podNet, NetResync: 50 * time.Millisecond,
		DataDir: e.dataDir, DNSListen: "127.0.0.1:0", ResolvConf: e.resolvConf}
	if e.options != nil {
		e.options(&o)
	}
	a, err := New(e.client, e.engine, o)
	if err != nil {
		t.Fatal(err)
	}
	e.agent = a
	go func() { done <- a.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	e.eventually("the node registers", func() error {
		_, err := e.client.CoreV1().Nodes().Get(ctx, node, metav1.GetOptions{})
		return err
	})
	return e
}

func (e *env) eventually(what string, f func() error) {
	e.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		err := f()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("%s: %v", what, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (e *env) create(p *corev1.Pod) *corev1.Pod {
	e.t.Helper()
	if p.Namespace == "" {
		p.Namespace = "default"
	}
	p.Spec.NodeName = node
	out, err := e.client.CoreV1().Pods(p.Namespace).Create(e.ctx, p, metav1.CreateOptions{})
	if err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *env) pod(name string) *corev1.Pod {
	e.t.Helper()
	p, err := e.client.CoreV1().Pods("default").Get(e.ctx, name, metav1.GetOptions{})
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}

// waitPod waits until check passes on the pod.
func (e *env) waitPod(name, what string, check func(p *corev1.Pod) error) *corev1.Pod {
	e.t.Helper()
	var p *corev1.Pod
	e.eventually(name+": "+what, func() error {
		var err error
		if p, err = e.client.CoreV1().Pods("default").Get(e.ctx, name, metav1.GetOptions{}); err != nil {
			return err
		}
		return check(p)
	})
	return p
}

func phase(want corev1.PodPhase) func(p *corev1.Pod) error {
	return func(p *corev1.Pod) error {
		if p.Status.Phase != want {
			return fmt.Errorf("phase %s, want %s: %+v", p.Status.Phase, want, p.Status.ContainerStatuses)
		}
		return nil
	}
}

func ready(p *corev1.Pod) error {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
			return nil
		}
	}
	return fmt.Errorf("not ready: %+v", p.Status)
}

func simple(name string, images ...string) *corev1.Pod {
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name}}
	for i, img := range images {
		p.Spec.Containers = append(p.Spec.Containers, corev1.Container{Name: fmt.Sprintf("c%d", i), Image: img})
	}
	return p
}

func TestNodeRegistration(t *testing.T) {
	e := start(t)
	n, err := e.client.CoreV1().Nodes().Get(e.ctx, node, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if n.Labels[corev1.LabelHostname] != node || n.Labels[corev1.LabelArchStable] != "amd64" || n.Labels[corev1.LabelOSStable] != "linux" {
		t.Errorf("labels %v", n.Labels)
	}
	if got := n.Status.Capacity.Cpu().Value(); got != 4 {
		t.Errorf("cpu %d", got)
	}
	if got := n.Status.Allocatable.Pods().Value(); got != maxPods {
		t.Errorf("pods %d", got)
	}
	if n.Status.NodeInfo.KubeletVersion != "v1.37.0-sax.test" || n.Status.Addresses[0].Address != "192.0.2.10" {
		t.Errorf("status %+v", n.Status)
	}
	e.eventually("the lease is renewed", func() error {
		l, err := e.client.CoordinationV1().Leases(corev1.NamespaceNodeLease).Get(e.ctx, node, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if len(l.OwnerReferences) != 1 || *l.Spec.HolderIdentity != node || time.Since(l.Spec.RenewTime.Time) > time.Second {
			return fmt.Errorf("lease %+v", l)
		}
		return nil
	})
	// the engine goes down: the node isn't ready
	e.engine.mu.Lock()
	e.engine.down = true
	e.engine.mu.Unlock()
	e.eventually("the node is NotReady", func() error {
		n, err := e.client.CoreV1().Nodes().Get(e.ctx, node, metav1.GetOptions{})
		if err != nil {
			return err
		}
		if n.Status.Conditions[0].Status != corev1.ConditionFalse || n.Status.Conditions[0].Reason != "ContainerRuntimeDown" {
			return fmt.Errorf("%+v", n.Status.Conditions[0])
		}
		return nil
	})
}

func TestRunPod(t *testing.T) {
	e := start(t)
	p := simple("web", "nginx")
	p.Labels = map[string]string{"app": "web"}
	p.Spec.Containers[0].Ports = []corev1.ContainerPort{{ContainerPort: 80, HostPort: 8080, Protocol: corev1.ProtocolTCP}}
	p.Spec.Containers[0].Command = []string{"run", "$(GREETING)"}
	p.Spec.Containers[0].Env = []corev1.EnvVar{
		{Name: "GREETING", Value: "hi"},
		{Name: "POD", ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.name"}}},
		{Name: "APP", ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.labels['app']"}}},
		{Name: "IP", ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "status.podIP"}}},
	}
	e.create(p)
	got := e.waitPod("web", "running and ready", func(p *corev1.Pod) error {
		if err := phase(corev1.PodRunning)(p); err != nil {
			return err
		}
		return ready(p)
	})
	if got.Status.PodIP == "" || got.Status.HostIP != "192.0.2.10" || got.Status.StartTime == nil {
		t.Errorf("status %+v", got.Status)
	}
	cs := got.Status.ContainerStatuses[0]
	if cs.State.Running == nil || !cs.Ready || !strings.HasPrefix(cs.ContainerID, "sax://") {
		t.Errorf("container status %+v", cs)
	}
	specs := e.engine.running("c0")
	if len(specs) != 1 {
		t.Fatalf("running %v", specs)
	}
	s := specs[0]
	if !strings.HasPrefix(s.NetworkMode, "container:") || strings.Join(s.Entrypoint, " ") != "run hi" {
		t.Errorf("spec %+v", s)
	}
	envs := strings.Join(s.Env, ",")
	if envs != "GREETING=hi,POD=web,APP=web,IP="+got.Status.PodIP {
		t.Errorf("env %s", envs)
	}
	sb := e.engine.running(sandboxName)
	if len(sb) != 1 || sb[0].Hostname != "web" || len(sb[0].Ports) != 1 || sb[0].Ports[0].HostPort != 8080 {
		t.Errorf("sandbox %+v", sb)
	}
	if e.engine.pulls[0] != "nginx" {
		t.Errorf("pulls %v", e.engine.pulls)
	}
}

func TestCrashRestart(t *testing.T) {
	e := start(t)
	e.create(simple("crash", "app"))
	e.waitPod("crash", "running", phase(corev1.PodRunning))
	e.engine.crash("c0", 2)
	got := e.waitPod("crash", "restarted", func(p *corev1.Pod) error {
		cs := p.Status.ContainerStatuses[0]
		if cs.RestartCount != 1 || cs.State.Running == nil {
			return fmt.Errorf("%+v", cs)
		}
		return nil
	})
	last := got.Status.ContainerStatuses[0].LastTerminationState.Terminated
	if last == nil || last.ExitCode != 2 || last.Reason != "Error" {
		t.Errorf("last state %+v", last)
	}
	// crashing again waits out a back-off, shown as CrashLoopBackOff
	e.engine.crash("c0", 1)
	e.waitPod("crash", "restarted twice", func(p *corev1.Pod) error {
		if cs := p.Status.ContainerStatuses[0]; cs.RestartCount != 2 || cs.State.Running == nil {
			return fmt.Errorf("%+v", cs)
		}
		return nil
	})
}

func TestCrashLoopBackOff(t *testing.T) {
	e := start(t)
	e.create(simple("loop", "fail"))
	e.waitPod("loop", "in CrashLoopBackOff", func(p *corev1.Pod) error {
		cs := p.Status.ContainerStatuses
		if len(cs) == 0 || cs[0].State.Waiting == nil || cs[0].State.Waiting.Reason != "CrashLoopBackOff" || cs[0].RestartCount < 2 {
			return fmt.Errorf("%+v", cs)
		}
		if p.Status.Phase != corev1.PodRunning {
			return fmt.Errorf("phase %s", p.Status.Phase)
		}
		return nil
	})
}

func TestRestartPolicies(t *testing.T) {
	e := start(t)
	never := simple("never", "fail")
	never.Spec.RestartPolicy = corev1.RestartPolicyNever
	e.create(never)
	onFail := simple("onfail", "ok")
	onFail.Spec.RestartPolicy = corev1.RestartPolicyOnFailure
	e.create(onFail)
	got := e.waitPod("never", "failed", phase(corev1.PodFailed))
	if term := got.Status.ContainerStatuses[0].State.Terminated; term == nil || term.ExitCode != 1 || term.Reason != "Error" {
		t.Errorf("state %+v", got.Status.ContainerStatuses[0].State)
	}
	e.waitPod("onfail", "succeeded", phase(corev1.PodSucceeded))
	e.eventually("the finished pods' sandboxes stop", func() error {
		if n := len(e.engine.running(sandboxName)); n != 0 {
			return fmt.Errorf("%d sandboxes run", n)
		}
		return nil
	})
	if p := e.pod("onfail"); p.Status.ContainerStatuses[0].RestartCount != 0 || p.Status.PodIP == "" {
		t.Errorf("status %+v", p.Status)
	}
}

func TestInitContainers(t *testing.T) {
	e := start(t)
	p := simple("init", "app")
	p.Spec.InitContainers = []corev1.Container{{Name: "i1", Image: "ok"}, {Name: "i2", Image: "ok"}}
	e.create(p)
	got := e.waitPod("init", "running", phase(corev1.PodRunning))
	for _, cs := range got.Status.InitContainerStatuses {
		if cs.State.Terminated == nil || cs.State.Terminated.Reason != "Completed" || !cs.Ready {
			t.Errorf("init %s: ready %v, %+v", cs.Name, cs.Ready, cs.State)
		}
	}
	// a failing init container fails a pod that never restarts
	bad := simple("badinit", "app")
	bad.Spec.RestartPolicy = corev1.RestartPolicyNever
	bad.Spec.InitContainers = []corev1.Container{{Name: "i1", Image: "fail"}}
	e.create(bad)
	got = e.waitPod("badinit", "failed", phase(corev1.PodFailed))
	if w := got.Status.ContainerStatuses[0].State.Waiting; w == nil || w.Reason != "PodInitializing" {
		t.Errorf("app state %+v", got.Status.ContainerStatuses[0].State)
	}
	if len(e.engine.running("c0")) != 1 {
		t.Errorf("the app ran after a failed init")
	}
}

func TestImagePull(t *testing.T) {
	e := start(t)
	e.create(simple("bad", "missing:1"))
	e.waitPod("bad", "ErrImagePull", func(p *corev1.Pod) error {
		cs := p.Status.ContainerStatuses
		if len(cs) == 0 || cs[0].State.Waiting == nil || cs[0].State.Waiting.Reason != "ErrImagePull" {
			return fmt.Errorf("%+v", cs)
		}
		return phase(corev1.PodPending)(p)
	})
	never := simple("never", "local")
	never.Spec.Containers[0].ImagePullPolicy = corev1.PullNever
	e.create(never)
	e.waitPod("never", "ErrImageNeverPull", func(p *corev1.Pod) error {
		cs := p.Status.ContainerStatuses
		if len(cs) == 0 || cs[0].State.Waiting == nil || cs[0].State.Waiting.Reason != "ErrImageNeverPull" {
			return fmt.Errorf("%+v", cs)
		}
		return nil
	})
}

func TestGracefulDelete(t *testing.T) {
	e := start(t)
	p := simple("bye", "app")
	p.Spec.Volumes = []corev1.Volume{{Name: "scratch", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}}
	p.Spec.Containers[0].VolumeMounts = []corev1.VolumeMount{{Name: "scratch", MountPath: "/scratch"}}
	p = e.create(p)
	e.waitPod("bye", "running", phase(corev1.PodRunning))
	if c, v := e.engine.count(); c != 2 || v != 1 {
		t.Fatalf("%d containers, %d volumes", c, v)
	}
	// an emptyDir is open to every user, as Kubernetes makes it
	e.engine.mu.Lock()
	vol := e.engine.volumes[volumeName(p, "scratch")]
	e.engine.mu.Unlock()
	if vol == nil || !vol.open {
		t.Fatalf("the emptyDir isn't opened: %+v", vol)
	}
	if err := e.client.CoreV1().Pods("default").Delete(e.ctx, "bye", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	e.eventually("the pod is gone", func() error {
		_, err := e.client.CoreV1().Pods("default").Get(e.ctx, "bye", metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("still there: %v", err)
	})
	e.eventually("its containers and volumes are removed", func() error {
		if c, v := e.engine.count(); c != 0 || v != 0 {
			return fmt.Errorf("%d containers, %d volumes", c, v)
		}
		return nil
	})
}

func TestOrphanCleanup(t *testing.T) {
	client := testcluster.Start(t)
	f := newFakeEngine()
	f.images[PauseImage] = true
	// containers of a pod deleted while the agent was down
	gone := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "gone", Namespace: "default", UID: "uid-gone"}}
	id, _ := f.Create(context.Background(), containerName(gone, "c0", 0), ContainerSpec{Image: "app", Labels: labelsFor(gone, "c0", 0, false)})
	_ = f.Start(context.Background(), id)
	_ = f.CreateVolume(context.Background(), "k8s-uid-gone-v", map[string]string{PodUIDLabel: "uid-gone"})
	a, err := New(client, f, Options{NodeName: node, NodeIP: "192.0.2.10", SyncPeriod: 20 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	defer func() { cancel(); <-done }()
	e := &env{t: t, ctx: ctx, client: client, engine: f}
	e.eventually("the orphans are removed", func() error {
		if c, v := f.count(); c != 0 || v != 0 {
			return fmt.Errorf("%d containers, %d volumes", c, v)
		}
		return nil
	})
}

func TestAdoptAfterRestart(t *testing.T) {
	client := testcluster.Start(t)
	f := newFakeEngine()
	f.images[PauseImage] = true
	run := func() context.CancelFunc {
		a, err := New(client, f, Options{NodeName: node, NodeIP: "192.0.2.10", SyncPeriod: 20 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- a.Run(ctx) }()
		return func() { cancel(); <-done }
	}
	stop := run()
	e := &env{t: t, ctx: context.Background(), client: client, engine: f}
	e.eventually("the node registers", func() error {
		_, err := client.CoreV1().Nodes().Get(e.ctx, node, metav1.GetOptions{})
		return err
	})
	e.create(simple("keep", "app"))
	e.waitPod("keep", "running", phase(corev1.PodRunning))
	stop()
	before, _ := f.count()
	stop = run()
	defer stop()
	time.Sleep(200 * time.Millisecond)
	if after, _ := f.count(); after != before || len(f.running("c0")) != 1 {
		t.Errorf("containers %d -> %d", before, after)
	}
	if p := e.pod("keep"); p.Status.ContainerStatuses[0].RestartCount != 0 {
		t.Errorf("restarted: %+v", p.Status.ContainerStatuses[0])
	}
}
