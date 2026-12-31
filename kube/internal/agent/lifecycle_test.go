package agent

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

func TestRunHook(t *testing.T) {
	f := newFakeEngine()
	f.images["app"] = true
	id, _ := f.Create(context.Background(), "x", ContainerSpec{Image: "app", Labels: map[string]string{containerLabel: "c"}})
	_ = f.Start(context.Background(), id)
	a := &Agent{engine: f}
	ctx := context.Background()
	c := &corev1.Container{Name: "c"}
	if err := a.runHook(ctx, id, c, &corev1.LifecycleHandler{Exec: &corev1.ExecAction{Command: []string{"true"}}}, ""); err != nil {
		t.Errorf("exec: %v", err)
	}
	f.setExec("c", 3)
	if err := a.runHook(ctx, id, c, &corev1.LifecycleHandler{Exec: &corev1.ExecAction{Command: []string{"false"}}}, ""); err == nil {
		t.Error("a failing command passed")
	}
	if err := a.runHook(ctx, "gone", c, &corev1.LifecycleHandler{Exec: &corev1.ExecAction{Command: []string{"x"}}}, ""); err == nil {
		t.Error("exec in a missing container passed")
	}
	srv := httptestServer(t)
	get := &corev1.LifecycleHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/hook", Port: intstr.FromInt(srv.port)}}
	if err := a.runHook(ctx, id, c, get, srv.host); err != nil {
		t.Errorf("httpGet: %v", err)
	}
	sleepy, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := a.runHook(sleepy, id, c, &corev1.LifecycleHandler{Sleep: &corev1.SleepAction{Seconds: 30}}, ""); err != nil || time.Since(start) > 5*time.Second {
		t.Errorf("sleep cut short: %v after %s", err, time.Since(start))
	}
	if err := a.runHook(ctx, id, c, &corev1.LifecycleHandler{Sleep: &corev1.SleepAction{Seconds: 0}}, ""); err != nil {
		t.Errorf("sleep 0: %v", err)
	}
	if err := a.runHook(ctx, id, c, &corev1.LifecycleHandler{TCPSocket: &corev1.TCPSocketAction{}}, ""); err == nil {
		t.Error("tcpSocket isn't a hook")
	}
	if err := a.runHook(ctx, id, c, &corev1.LifecycleHandler{}, ""); err != nil {
		t.Errorf("no action: %v", err)
	}
}

func TestSpecContainer(t *testing.T) {
	p := &corev1.Pod{Spec: corev1.PodSpec{InitContainers: []corev1.Container{{Name: "i"}}, Containers: []corev1.Container{{Name: "m"}}}}
	if specContainer(p, "m", false) == nil || specContainer(p, "i", true) == nil || specContainer(p, "i", false) != nil ||
		specContainer(nil, "m", false) != nil || findContainer(p, "i") == nil || findContainer(p, "x") != nil {
		t.Error("lookups")
	}
}

// A failing postStart hook kills the container, which restarts; a
// preStop hook runs when the pod is deleted.
func TestLifecycleHooks(t *testing.T) {
	e := start(t)
	e.engine.images["app"] = true
	p := simple("hooks", "app")
	p.Spec.Containers[0].Lifecycle = &corev1.Lifecycle{
		PostStart: &corev1.LifecycleHandler{Exec: &corev1.ExecAction{Command: []string{"poststart"}}},
		PreStop:   &corev1.LifecycleHandler{Exec: &corev1.ExecAction{Command: []string{"prestop"}}},
	}
	e.engine.setExec("c0", 1) // the postStart hook fails
	e.create(p)
	e.waitPod("hooks", "a restart after its hook failed", func(p *corev1.Pod) error {
		if len(p.Status.ContainerStatuses) == 0 || p.Status.ContainerStatuses[0].RestartCount < 1 {
			return fmt.Errorf("%+v", p.Status.ContainerStatuses)
		}
		return nil
	})
	e.engine.setExec("c0", 0)
	e.waitPod("hooks", "running", ready)
	if err := e.client.CoreV1().Pods("default").Delete(e.ctx, "hooks", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	e.eventually("the pod is gone", func() error {
		if _, err := e.client.CoreV1().Pods("default").Get(e.ctx, "hooks", metav1.GetOptions{}); err == nil {
			return fmt.Errorf("still there")
		}
		return nil
	})
}

func TestTerminationMessage(t *testing.T) {
	e := start(t)
	e.engine.images["app"] = true
	p := simple("term", "app")
	p.Spec.RestartPolicy = corev1.RestartPolicyNever
	p.Spec.Containers[0].TerminationMessagePath = "/dev/msg"
	p = e.create(p)
	e.waitPod("term", "running", phase(corev1.PodRunning))
	spec := e.engine.running("c0")[0]
	var file string
	for _, b := range spec.Binds {
		if src, ok := strings.CutSuffix(b, ":/dev/msg"); ok {
			file = src
		}
	}
	if file == "" {
		t.Fatalf("no termination file in %v", spec.Binds)
	}
	if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o666 {
		t.Fatalf("termination file %v %v", fi, err)
	}
	if err := os.WriteFile(file, []byte("DONE"), 0o666); err != nil {
		t.Fatal(err)
	}
	e.engine.crash("c0", 0)
	got := e.waitPod("term", "succeeded", phase(corev1.PodSucceeded))
	if st := got.Status.ContainerStatuses[0].State.Terminated; st == nil || st.Message != "DONE" {
		t.Errorf("terminated %+v", st)
	}
}

func TestTerminationFallbackToLogs(t *testing.T) {
	e := start(t)
	p := simple("logs", "fail")
	p.Spec.RestartPolicy = corev1.RestartPolicyNever
	p.Spec.Containers[0].TerminationMessagePolicy = corev1.TerminationMessageFallbackToLogsOnError
	e.engine.images["fail"] = true
	e.create(p)
	got := e.waitPod("logs", "failed", phase(corev1.PodFailed))
	if st := got.Status.ContainerStatuses[0].State.Terminated; st == nil || !strings.Contains(st.Message, "started fail") {
		t.Errorf("terminated %+v", st)
	}
}

func TestTerminationHelpers(t *testing.T) {
	if terminationPath(&corev1.Container{}) != "/dev/termination-log" || terminationPath(&corev1.Container{TerminationMessagePath: "/x"}) != "/x" {
		t.Error("terminationPath")
	}
	if readTerminationFile("") != "" || readTerminationFile("/no/such/file") != "" {
		t.Error("no file, no message")
	}
	if got := lastBytes([]byte("abcdef"), 3); got != "def" {
		t.Errorf("lastBytes %q", got)
	}
	if got := withTermination(ContainerSpec{}, &corev1.Container{TerminationMessagePath: "/a:b"}, "/f"); len(got.Binds) != 0 {
		t.Errorf("a path with a colon can't be bound: %v", got.Binds)
	}
	if got := withTermination(ContainerSpec{}, &corev1.Container{}, ""); len(got.Binds) != 0 {
		t.Errorf("no file: %v", got.Binds)
	}
	a := &Agent{}
	if f, err := a.terminationFile(&corev1.Pod{}, "c", 0); f != "" || err != nil {
		t.Errorf("no data dir: %q %v", f, err)
	}
	big := strings.Repeat("x", maxTerminationMessage+10)
	file := t.TempDir() + "/m"
	if err := os.WriteFile(file, []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readTerminationFile(file); len(got) != maxTerminationMessage {
		t.Errorf("message of %d bytes", len(got))
	}
}

func TestResourceField(t *testing.T) {
	c := corev1.Container{Name: "app", Resources: corev1.ResourceRequirements{
		Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1250m"), corev1.ResourceMemory: resource.MustParse("64Mi")},
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("250m"), corev1.ResourceMemory: resource.MustParse("32Mi")},
	}}
	p := &corev1.Pod{Spec: corev1.PodSpec{Containers: []corev1.Container{c, {Name: "bare"}}}}
	alloc := corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourceMemory: resource.MustParse("8Gi")}
	for _, tc := range []struct {
		container, res, divisor, want string
	}{
		{"app", "limits.cpu", "", "2"},
		{"app", "limits.cpu", "1m", "1250"},
		{"app", "requests.cpu", "", "1"},
		{"app", "limits.memory", "", "67108864"},
		{"app", "requests.memory", "1Mi", "32"},
		{"bare", "limits.cpu", "", "4"},
		{"bare", "limits.memory", "1Gi", "8"},
		{"bare", "requests.memory", "", "0"},
	} {
		sel := &corev1.ResourceFieldSelector{ContainerName: tc.container, Resource: tc.res}
		if tc.divisor != "" {
			sel.Divisor = resource.MustParse(tc.divisor)
		}
		got, err := resourceField(p, nil, sel, alloc)
		if err != nil || got != tc.want {
			t.Errorf("%s %s /%s: %q %v, want %s", tc.container, tc.res, tc.divisor, got, err, tc.want)
		}
	}
	if got, err := resourceField(p, &p.Spec.Containers[0], &corev1.ResourceFieldSelector{Resource: "limits.cpu"}, alloc); got != "2" || err != nil {
		t.Errorf("own container: %q %v", got, err)
	}
	for _, sel := range []*corev1.ResourceFieldSelector{{ContainerName: "nope", Resource: "limits.cpu"}, {Resource: "limits.cpu"}, {ContainerName: "app", Resource: "cpu"}} {
		if _, err := resourceField(p, nil, sel, alloc); err == nil {
			t.Errorf("%+v passed", sel)
		}
	}
	files, err := downwardFiles(p, []corev1.DownwardAPIVolumeFile{{Path: "cpu", ResourceFieldRef: &corev1.ResourceFieldSelector{ContainerName: "app", Resource: "limits.cpu", Divisor: resource.MustParse("1m")}}}, nil, alloc)
	if err != nil || string(files["cpu"].data) != "1250" {
		t.Errorf("downward volume: %v %v", files, err)
	}
	if _, err := downwardFiles(p, []corev1.DownwardAPIVolumeFile{{Path: "x"}}, nil, alloc); err == nil {
		t.Error("an item with no field passed")
	}
	var a Agent
	if a.allocatable() != nil {
		t.Error("allocatable before the node's status")
	}
	a.alloc.Store(&alloc)
	if a.allocatable() == nil {
		t.Error("allocatable after")
	}
}
