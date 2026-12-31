package agent

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
)

func byType(conds []corev1.PodCondition) map[corev1.PodConditionType]corev1.PodCondition {
	out := map[corev1.PodConditionType]corev1.PodCondition{}
	for _, c := range conds {
		out[c.Type] = c
	}
	return out
}

func TestPodConditions(t *testing.T) {
	running := corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	failed := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1}}
	ok := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{}}
	p := &corev1.Pod{Spec: corev1.PodSpec{ReadinessGates: []corev1.PodReadinessGate{{ConditionType: "example.com/gate"}}}}

	st := &corev1.PodStatus{Phase: corev1.PodPending,
		InitContainerStatuses: []corev1.ContainerStatus{{Name: "i1", State: failed}, {Name: "i2"}},
		ContainerStatuses:     []corev1.ContainerStatus{{Name: "c1"}, {Name: "c2"}}}
	c := byType(podConditions(p, st, true))
	if c[corev1.PodInitialized].Reason != "ContainersNotInitialized" || c[corev1.PodInitialized].Message != "containers with incomplete status: [i1 i2]" {
		t.Errorf("initialized %+v", c[corev1.PodInitialized])
	}
	if c[corev1.ContainersReady].Reason != "ContainersNotReady" || c[corev1.PodReady].Message != "containers with unready status: [c1 c2]" {
		t.Errorf("ready %+v %+v", c[corev1.ContainersReady], c[corev1.PodReady])
	}
	if c[corev1.PodReadyToStartContainers].Status != corev1.ConditionTrue {
		t.Errorf("sandbox %+v", c[corev1.PodReadyToStartContainers])
	}

	st = &corev1.PodStatus{Phase: corev1.PodRunning, InitContainerStatuses: []corev1.ContainerStatus{{Name: "i1", State: ok}},
		ContainerStatuses: []corev1.ContainerStatus{{Name: "c1", State: running, Ready: true}}}
	c = byType(podConditions(p, st, true))
	if c[corev1.PodInitialized].Status != corev1.ConditionTrue || c[corev1.ContainersReady].Status != corev1.ConditionTrue {
		t.Errorf("running %+v", c)
	}
	if c[corev1.PodReady].Status != corev1.ConditionFalse || c[corev1.PodReady].Reason != "ReadinessGatesNotReady" {
		t.Errorf("gated %+v", c[corev1.PodReady])
	}
	p.Status.Conditions = []corev1.PodCondition{{Type: "example.com/gate", Status: corev1.ConditionTrue}}
	if c = byType(podConditions(p, st, true)); c[corev1.PodReady].Status != corev1.ConditionTrue {
		t.Errorf("gate passed %+v", c[corev1.PodReady])
	}

	st = &corev1.PodStatus{Phase: corev1.PodSucceeded, ContainerStatuses: []corev1.ContainerStatus{{Name: "c1", State: ok}}}
	c = byType(podConditions(&corev1.Pod{}, st, false))
	if c[corev1.ContainersReady].Reason != "PodCompleted" || c[corev1.PodInitialized].Reason != "PodCompleted" ||
		c[corev1.PodReadyToStartContainers].Status != corev1.ConditionFalse {
		t.Errorf("completed %+v", c)
	}
}
