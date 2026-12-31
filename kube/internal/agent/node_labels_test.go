package agent

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// The agent leaves out what NodeRestriction would refuse it: labels only
// the admins set, and a change to its hostname label.
func TestNodeLabelsNodeRestriction(t *testing.T) {
	for k, want := range map[string]bool{
		"node-restriction.kubernetes.io/zone": true, "a.node-restriction.kubernetes.io/x": true,
		"team": false, "example.com/x": false,
	} {
		if lockedLabel(k, nil) != want {
			t.Errorf("%s: %v", k, !want)
		}
	}
	if !lockedLabel(corev1.LabelHostname, map[string]string{corev1.LabelHostname: "x"}) || lockedLabel(corev1.LabelHostname, nil) {
		t.Error("the hostname label")
	}

	old := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1", Labels: map[string]string{corev1.LabelHostname: "renamed"}}}
	a := &Agent{client: fake.NewClientset(old), opts: Options{NodeName: "n1",
		Labels: map[string]string{"team": "a", "node-restriction.kubernetes.io/zone": "z"}}}
	a.opts.defaults()
	ip := "10.0.0.1"
	a.nodeIP.Store(&ip)
	l := a.nodeLabels(EngineInfo{})
	if l["team"] != "a" || l["node-restriction.kubernetes.io/zone"] != "" {
		t.Fatalf("labels %v", l)
	}
	if err := a.register(context.Background(), EngineInfo{}); err != nil {
		t.Fatal(err)
	}
	n, _ := a.client.CoreV1().Nodes().Get(context.Background(), "n1", metav1.GetOptions{})
	if n.Labels[corev1.LabelHostname] != "renamed" || n.Labels["team"] != "a" {
		t.Fatalf("labels %v", n.Labels)
	}
}
