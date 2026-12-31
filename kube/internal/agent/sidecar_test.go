package agent

import (
	"fmt"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

// A sidecar (an init container with restartPolicy Always) lets the pod's
// containers start once it runs, is ready beside them, and is restarted
// when it exits, whatever the pod's restart policy.
func TestSidecars(t *testing.T) {
	e := start(t)
	always := corev1.ContainerRestartPolicyAlways
	p := simple("side", "app")
	p.Spec.RestartPolicy = corev1.RestartPolicyNever
	p.Spec.InitContainers = []corev1.Container{{Name: "first", Image: "ok"}, {Name: "proxy", Image: "app", RestartPolicy: &always}}
	e.create(p)
	got := e.waitPod("side", "running", phase(corev1.PodRunning))
	if s := got.Status.InitContainerStatuses[1]; s.State.Running == nil || !s.Ready {
		t.Errorf("sidecar %+v", s)
	}
	for _, c := range got.Status.Conditions {
		if c.Type == corev1.PodInitialized && c.Status != corev1.ConditionTrue {
			t.Errorf("initialized %+v", c)
		}
	}
	if !e.engine.crash("proxy", 1) {
		t.Fatal("no sidecar run")
	}
	e.waitPod("side", "the sidecar restarted", func(p *corev1.Pod) error {
		if s := p.Status.InitContainerStatuses[1]; s.RestartCount != 1 || s.State.Running == nil {
			return fmt.Errorf("sidecar %+v", s)
		}
		if p.Status.Phase != corev1.PodRunning {
			return fmt.Errorf("phase %s", p.Status.Phase)
		}
		return nil
	})
}

func TestSidecarHelpers(t *testing.T) {
	always, never := corev1.ContainerRestartPolicyAlways, corev1.ContainerRestartPolicy("Never")
	side := &corev1.Container{Name: "s", RestartPolicy: &always}
	plain := &corev1.Container{Name: "i"}
	p := &corev1.Pod{Spec: corev1.PodSpec{RestartPolicy: corev1.RestartPolicyOnFailure, InitContainers: []corev1.Container{*plain, *side}}}
	tests := []struct {
		name string
		c    *corev1.Container
		r    *run
		done bool
	}{
		{"not run", side, nil, false},
		{"sidecar running", side, &run{state: ContainerState{Running: true}}, true},
		{"sidecar not started", side, &run{state: ContainerState{Running: true}, probes: &prober{}}, false},
		{"init running", plain, &run{state: ContainerState{Running: true}}, false},
	}
	for _, tt := range tests {
		if got := initDone(tt.c, tt.r); got != tt.done {
			t.Errorf("%s: done %v", tt.name, got)
		}
	}
	if restartPolicy(p, side) != corev1.RestartPolicyAlways || restartPolicy(p, plain) != corev1.RestartPolicyOnFailure {
		t.Error("restart policies")
	}
	if !sidecarNamed(p, "s") || sidecarNamed(p, "i") || isSidecar(&corev1.Container{RestartPolicy: &never}) {
		t.Error("sidecars")
	}
}
