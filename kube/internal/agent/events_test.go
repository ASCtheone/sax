package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
)

// event is one the agent recorded: about what (a container's field path,
// or a kind and name), and its reason and message.
type event struct {
	about, eventType, reason, message string
}

// eventLog collects the agent's events.
type eventLog struct {
	mu     sync.Mutex
	events []event
}

func (l *eventLog) Event(obj runtime.Object, eventType, reason, message string) {
	about := fmt.Sprintf("%T", obj)
	if ref, ok := obj.(*corev1.ObjectReference); ok {
		about = ref.Kind + "/" + ref.Name
		if ref.FieldPath != "" {
			about += ":" + ref.FieldPath
		}
	} else if p, ok := obj.(*corev1.Pod); ok {
		about = "Pod/" + p.Name
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, event{about, eventType, reason, message})
}

func (l *eventLog) Eventf(obj runtime.Object, eventType, reason, format string, args ...any) {
	l.Event(obj, eventType, reason, fmt.Sprintf(format, args...))
}

func (l *eventLog) AnnotatedEventf(obj runtime.Object, _ map[string]string, eventType, reason, format string, args ...any) {
	l.Eventf(obj, eventType, reason, format, args...)
}

// has is nil if an event about about, with reason, has message in its.
func (l *eventLog) has(about, reason, message string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, e := range l.events {
		if e.about == about && e.reason == reason && strings.Contains(e.message, message) {
			return nil
		}
	}
	return fmt.Errorf("no %s %s %q in %+v", about, reason, message, l.events)
}

// startRecording runs an agent whose events go to the returned log.
func startRecording(t *testing.T) (*env, *eventLog) {
	t.Helper()
	log := &eventLog{}
	e := startWith(t, func(e *env) { e.options = func(o *Options) { o.Events = log } })
	return e, log
}

func (e *env) wantEvent(log *eventLog, about, reason, message string) {
	e.t.Helper()
	e.eventually(about+" "+reason, func() error { return log.has(about, reason, message) })
}

func TestContainerEvents(t *testing.T) {
	e, log := startRecording(t)
	e.wantEvent(log, "Node/"+node, reasonStarting, "Starting kubelet.")
	e.wantEvent(log, "Node/"+node, reasonNodeReady, "Node "+node+" status is now: NodeReady")
	e.engine.images["present:1"] = true
	e.create(simple("web", "app:1", "present:1"))
	e.waitPod("web", "running", phase(corev1.PodRunning))
	c0, c1 := "Pod/web:spec.containers{c0}", "Pod/web:spec.containers{c1}"
	e.wantEvent(log, c0, reasonPulling, `Pulling image "app:1"`)
	e.wantEvent(log, c0, reasonPulled, `Successfully pulled image "app:1"`)
	e.wantEvent(log, c1, reasonPulled, `Container image "present:1" already present on machine`)
	e.wantEvent(log, c0, reasonCreated, "Created container: c0")
	e.wantEvent(log, c0, reasonStarted, "Started container c0")
	if err := e.client.CoreV1().Pods("default").Delete(e.ctx, "web", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	e.wantEvent(log, c0, reasonKilling, "Stopping container c0")
}

func TestImagePullEvents(t *testing.T) {
	e, log := startRecording(t)
	e.create(simple("bad", "missing:1"))
	c0 := "Pod/bad:spec.containers{c0}"
	e.wantEvent(log, c0, reasonFailed, `Failed to pull image "missing:1"`)
	e.wantEvent(log, c0, reasonFailed, "Error: ErrImagePull")
	e.wantEvent(log, c0, reasonBackOff, `Back-off pulling image "missing:1"`)
}

func TestProbeEvents(t *testing.T) {
	probe := &corev1.Probe{ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"check"}}}, PeriodSeconds: 1, FailureThreshold: 1}
	c0 := "Pod/probed:spec.containers{c0}"
	t.Run("liveness", func(t *testing.T) {
		e, log := startRecording(t)
		p := simple("probed", "app:1")
		p.Spec.Containers[0].LivenessProbe = probe
		e.engine.setExec("c0", 1)
		e.create(p)
		e.wantEvent(log, c0, reasonUnhealthy, "Liveness probe failed: command exited with 1")
		e.wantEvent(log, c0, reasonKilling, "Container c0 liveness probe failed")
		e.wantEvent(log, c0, reasonBackOff, "Back-off restarting failed container c0 in pod probed_default")
	})
	t.Run("readiness", func(t *testing.T) {
		e, log := startRecording(t)
		p := simple("probed", "app:1")
		p.Spec.Containers[0].ReadinessProbe = probe
		e.engine.setExec("c0", 1)
		e.create(p)
		e.wantEvent(log, c0, reasonUnhealthy, "Readiness probe failed: command exited with 1")
	})
}

func TestReadyChanged(t *testing.T) {
	log := &eventLog{}
	a := &Agent{opts: Options{NodeName: "n1"}, events: log}
	st := func(s corev1.ConditionStatus) corev1.NodeStatus {
		return corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: s}}}
	}
	ready, notReady := st(corev1.ConditionTrue), st(corev1.ConditionFalse)
	a.readyChanged(&ready, ready)    // no change
	a.readyChanged(nil, notReady)    // new and not ready: nothing to say
	a.readyChanged(&notReady, ready) // NodeReady
	a.readyChanged(&ready, notReady) // NodeNotReady
	if len(log.events) != 2 || log.events[0].reason != reasonNodeReady || log.events[1].reason != reasonNodeNotReady {
		t.Fatalf("events %+v", log.events)
	}
}

func TestFailedMountOnce(t *testing.T) {
	log := &eventLog{}
	w := &worker{a: &Agent{events: log}}
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p"}}
	w.failedMount(p, errors.New("secret s not found"))
	w.failedMount(p, errors.New("secret s not found"))
	w.failedMount(p, errors.New("configmap c not found"))
	if len(log.events) != 2 || log.events[0].reason != reasonFailedMount || !strings.Contains(log.events[1].message, "configmap c") {
		t.Fatalf("events %+v", log.events)
	}
}

func TestStartEventsWritesKubeletEvents(t *testing.T) {
	client := fake.NewClientset()
	a, err := New(client, newFakeEngine(), Options{NodeName: "n1", NodeIP: "192.0.2.10"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer a.startEvents(ctx)()
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "default", UID: "u1"}}
	a.events.Event(containerRef(p, "c", false), corev1.EventTypeNormal, reasonStarted, "Started container c")
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		l, err := client.CoreV1().Events("default").List(ctx, metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if len(l.Items) == 1 {
			ev := l.Items[0]
			if ev.Source.Component != Component || ev.Source.Host != "n1" || ev.ReportingController != Component || ev.ReportingInstance != "n1" ||
				ev.InvolvedObject.FieldPath != "spec.containers{c}" || ev.InvolvedObject.UID != "u1" {
				t.Fatalf("event %+v", ev)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("no event written")
}
