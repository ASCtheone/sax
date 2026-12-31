package agent

import (
	"fmt"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// An ephemeral container added to a running pod runs once in its
// sandbox, is reported, and isn't restarted when it exits.
func TestEphemeralContainers(t *testing.T) {
	e := start(t)
	e.engine.images["app"], e.engine.images["debug"] = true, true
	pod := e.create(simple("eph", "app"))
	pod = e.waitPod("eph", "running", phase(corev1.PodRunning))
	pod.Spec.EphemeralContainers = []corev1.EphemeralContainer{{EphemeralContainerCommon: corev1.EphemeralContainerCommon{
		Name: "debugger", Image: "debug", Command: []string{"sh"}, ImagePullPolicy: corev1.PullIfNotPresent,
		TerminationMessagePolicy: corev1.TerminationMessageReadFile}}}
	if _, err := e.client.CoreV1().Pods("default").UpdateEphemeralContainers(e.ctx, "eph", pod, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	e.waitPod("eph", "the ephemeral container running", func(p *corev1.Pod) error {
		if s := p.Status.EphemeralContainerStatuses; len(s) != 1 || s[0].Name != "debugger" || s[0].State.Running == nil || s[0].Ready {
			return fmt.Errorf("statuses %+v", s)
		}
		return nil
	})
	specs := e.engine.running("debugger")
	if len(specs) != 1 || specs[0].Labels[ephemeralLabel] != "true" || specs[0].Image != "debug" {
		t.Fatalf("runs %+v", specs)
	}
	if !e.engine.crash("debugger", 0) {
		t.Fatal("no run to stop")
	}
	e.waitPod("eph", "the ephemeral container terminated", func(p *corev1.Pod) error {
		if s := p.Status.EphemeralContainerStatuses; len(s) != 1 || s[0].State.Terminated == nil {
			return fmt.Errorf("statuses %+v", s)
		}
		return nil
	})
	time.Sleep(300 * time.Millisecond)
	if len(e.engine.running("debugger")) != 0 {
		t.Error("the ephemeral container was restarted")
	}
	if got := e.waitPod("eph", "still running", phase(corev1.PodRunning)); got.Status.ContainerStatuses[0].RestartCount != 0 {
		t.Errorf("the pod's container restarted: %+v", got.Status.ContainerStatuses)
	}
}

func TestEphemeralHelpers(t *testing.T) {
	p := &corev1.Pod{Spec: corev1.PodSpec{EphemeralContainers: []corev1.EphemeralContainer{{EphemeralContainerCommon: corev1.EphemeralContainerCommon{Name: "d", Image: "i"}}}}}
	if !isEphemeral(p, "d") || isEphemeral(p, "c") {
		t.Error("isEphemeral")
	}
	if cs := ephemeralContainers(p); len(cs) != 1 || cs[0].Name != "d" || cs[0].Image != "i" {
		t.Errorf("containers %+v", cs)
	}
}
