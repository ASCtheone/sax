package agent

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
)

// The cache lags the API: a pod it does not have running yet is looked
// up there, if it is on this node.
func TestStreamPodFallsBackToTheAPI(t *testing.T) {
	running := func(name, node string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name},
			Spec:   corev1.PodSpec{NodeName: node},
			Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.0.0.5"}}
	}
	idx := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
	stale := running("web", "n1")
	stale.Status = corev1.PodStatus{Phase: corev1.PodPending}
	_ = idx.Add(stale)
	a := &Agent{client: fake.NewClientset(running("web", "n1"), running("other", "n2")),
		pods: corelisters.NewPodLister(idx), opts: Options{NodeName: "n1"}}
	isRunning := func(p *corev1.Pod) bool { return p.Status.Phase == corev1.PodRunning }
	ctx := context.Background()
	p, err := a.streamPod(ctx, "default", "web", isRunning)
	if err != nil || p.Status.PodIP != "10.0.0.5" {
		t.Fatalf("web = %v %v", p, err)
	}
	if _, err := a.streamPod(ctx, "default", "other", isRunning); err == nil {
		t.Fatal("a pod on another node")
	}
	if _, err := a.streamPod(ctx, "default", "missing", isRunning); err == nil {
		t.Fatal("a missing pod")
	}
}
