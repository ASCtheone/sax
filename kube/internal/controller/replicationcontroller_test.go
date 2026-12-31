package controller

import (
	"fmt"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestReplicationController(t *testing.T) {
	c := newCluster(t)
	c.run("one")
	c.kubelet()
	orphan := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "stray", Labels: map[string]string{"app": "rc"}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "i"}}}}
	if _, err := c.client.CoreV1().Pods("default").Create(c.ctx, orphan, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	tmpl := template("rc", "i")
	rc := &corev1.ReplicationController{ObjectMeta: metav1.ObjectMeta{Name: "rc"}, Spec: corev1.ReplicationControllerSpec{
		Replicas: ptr(int32(3)), Selector: map[string]string{"app": "rc"}, Template: &tmpl}}
	if _, err := c.client.CoreV1().ReplicationControllers("default").Create(c.ctx, rc, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	owned := func(want int) func() (bool, string) {
		return func() (bool, string) {
			pods := c.pods("default", map[string]string{"app": "rc"})
			n := 0
			for _, p := range pods {
				if ref := metav1.GetControllerOf(&p); ref != nil && ref.Kind == "ReplicationController" {
					n++
				}
			}
			rc, _ := c.client.CoreV1().ReplicationControllers("default").Get(c.ctx, "rc", metav1.GetOptions{})
			return len(pods) == want && n == want && rc.Status.Replicas == int32(want) && rc.Status.ReadyReplicas == int32(want),
				fmt.Sprintf("%d pods, %d owned, status %+v", len(pods), n, rc.Status)
		}
	}
	c.eventually("adopted and scaled up", owned(3))
	sc, err := c.client.CoreV1().ReplicationControllers("default").GetScale(c.ctx, "rc", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	sc.Spec.Replicas = 1
	if _, err := c.client.CoreV1().ReplicationControllers("default").UpdateScale(c.ctx, "rc", sc, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("scaled down", owned(1))
	if err := c.client.CoreV1().ReplicationControllers("default").Delete(c.ctx, "rc", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("its pods collected", func() (bool, string) {
		n := len(c.pods("default", map[string]string{"app": "rc"}))
		return n == 0, fmt.Sprintf("%d pods", n)
	})
}
