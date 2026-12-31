package agent

import (
	"fmt"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// A pod past its activeDeadlineSeconds fails with DeadlineExceeded; its
// containers are stopped and stay so.
func TestActiveDeadline(t *testing.T) {
	e := start(t)
	e.engine.images["app"] = true
	p := simple("deadline", "app")
	long := int64(3600)
	p.Spec.ActiveDeadlineSeconds = &long
	e.create(p)
	e.waitPod("deadline", "running", ready)
	// shortened while it runs, as kubectl edit may
	cur := e.pod("deadline")
	short := int64(1)
	cur.Spec.ActiveDeadlineSeconds = &short
	if _, err := e.client.CoreV1().Pods("default").Update(e.ctx, cur, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	got := e.waitPod("deadline", "failed past its deadline", func(p *corev1.Pod) error {
		if p.Status.Phase != corev1.PodFailed || p.Status.Reason != reasonDeadlineExceeded {
			return fmt.Errorf("%s %q", p.Status.Phase, p.Status.Reason)
		}
		return nil
	})
	if got.Status.Message != messageDeadlineExceeded || got.Status.PodIP == "" {
		t.Errorf("status %+v", got.Status)
	}
	if st := got.Status.ContainerStatuses[0].State.Terminated; st == nil {
		t.Errorf("container %+v", got.Status.ContainerStatuses[0].State)
	}
	if n := len(e.engine.running("c0")); n != 0 {
		t.Errorf("%d containers still run", n)
	}
}
