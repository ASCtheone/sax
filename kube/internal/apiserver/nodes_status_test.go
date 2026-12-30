package apiserver

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
)

// kubectl's STATUS column for nodes.
func TestNodeStatus(t *testing.T) {
	for _, c := range []struct {
		status        corev1.ConditionStatus
		none, cordons bool
		want          string
	}{
		{status: corev1.ConditionTrue, want: "Ready"},
		{status: corev1.ConditionFalse, want: "NotReady"},
		{status: corev1.ConditionUnknown, want: "NotReady"},
		{none: true, want: "Unknown"},
		{status: corev1.ConditionTrue, cordons: true, want: "Ready,SchedulingDisabled"},
	} {
		n := &corev1.Node{Spec: corev1.NodeSpec{Unschedulable: c.cordons}}
		if !c.none {
			n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: c.status}}
		}
		if got := nodeStatus(n); got != c.want {
			t.Errorf("%+v: %s", c, got)
		}
	}
}
