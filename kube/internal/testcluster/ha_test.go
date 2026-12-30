package testcluster

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
)

// Three API servers on one replicated store: what one is told, the
// others answer and watch at once.
func TestHA(t *testing.T) {
	cs := StartHA(t, 3)
	ctx := context.Background()
	w, err := cs[2].CoreV1().ConfigMaps("default").Watch(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Stop()
	cm, err := cs[0].CoreV1().ConfigMaps("default").Create(ctx, &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "a"}, Data: map[string]string{"k": "v"}}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got, err := cs[1].CoreV1().ConfigMaps("default").Get(ctx, "a", metav1.GetOptions{})
	if err != nil || got.ResourceVersion != cm.ResourceVersion || got.UID != cm.UID {
		t.Fatalf("get on another server = %v %v", got, err)
	}
	select {
	case ev := <-w.ResultChan():
		if ev.Type != watch.Added || ev.Object.(*corev1.ConfigMap).Name != "a" {
			t.Fatalf("event = %v", ev)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no event on the third server")
	}
	got.Data["k"] = "w"
	if _, err := cs[2].CoreV1().ConfigMaps("default").Update(ctx, got, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := cs[0].CoreV1().ConfigMaps("default").Update(ctx, cm, metav1.UpdateOptions{}); err == nil {
		t.Fatal("a stale update on another server went through")
	}
}
