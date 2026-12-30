package controller

import (
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func (c *cluster) boundPod(name, node string, tolerations ...corev1.Toleration) {
	c.t.Helper()
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
		Spec: corev1.PodSpec{NodeName: node, Tolerations: tolerations, Containers: []corev1.Container{{Name: "c", Image: "i"}}}}
	if _, err := c.client.CoreV1().Pods("default").Create(c.ctx, p, metav1.CreateOptions{}); err != nil {
		c.t.Fatal(err)
	}
}

func (c *cluster) heartbeat(name string) {
	c.t.Helper()
	n, err := c.client.CoreV1().Nodes().Get(c.ctx, name, metav1.GetOptions{})
	if err != nil {
		c.t.Fatal(err)
	}
	n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue, LastHeartbeatTime: metav1.Now()}}
	if _, err := c.client.CoreV1().Nodes().UpdateStatus(c.ctx, n, metav1.UpdateOptions{}); err != nil {
		c.t.Fatal(err)
	}
}

func (c *cluster) podState(name string) string {
	p, err := c.client.CoreV1().Pods("default").Get(c.ctx, name, metav1.GetOptions{})
	switch {
	case err != nil:
		return "gone"
	case p.DeletionTimestamp != nil:
		return "deleting"
	}
	return "running"
}

func (c *cluster) taints(name string) string {
	n, err := c.client.CoreV1().Nodes().Get(c.ctx, name, metav1.GetOptions{})
	if err != nil {
		return err.Error()
	}
	ready := readyCondition(n)
	return fmt.Sprintf("%v %v", ready.Status, n.Spec.Taints)
}

func TestNodeLifecycle(t *testing.T) {
	c := newCluster(t)
	c.node("n1", nil, "")
	c.heartbeat("n1")
	two := int64(2)
	unreachable := corev1.Toleration{Key: corev1.TaintNodeUnreachable, Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute}
	brief := unreachable
	brief.TolerationSeconds = &two
	zero := int64(0)
	none := unreachable // the API server's default is 300s: none at all
	none.TolerationSeconds = &zero
	c.boundPod("plain", "n1", none)
	c.boundPod("brief", "n1", brief)
	c.boundPod("stays", "n1", unreachable)
	c.boundPod("orphan", "ghost")
	p, err := c.client.CoreV1().Pods("default").Get(c.ctx, "stays", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	if _, err := c.client.CoreV1().Pods("default").UpdateStatus(c.ctx, p, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.runWith("one", func(o *Options) { o.NodeGracePeriod = time.Second })
	c.eventually("orphan removed", func() (bool, string) { s := c.podState("orphan"); return s == "gone", s })
	c.eventually("node unreachable", func() (bool, string) {
		s := c.taints("n1")
		return strings.HasPrefix(s, "Unknown [{node.kubernetes.io/unreachable  NoExecute "), s
	})
	c.eventually("its pods not ready", func() (bool, string) {
		p, err := c.client.CoreV1().Pods("default").Get(c.ctx, "stays", metav1.GetOptions{})
		if err != nil {
			return false, err.Error()
		}
		return p.Status.Conditions[0].Status == corev1.ConditionFalse && p.Status.Conditions[0].Reason == "NodeNotReady", fmt.Sprint(p.Status.Conditions)
	})
	c.eventually("untolerating pod evicted", func() (bool, string) { s := c.podState("plain"); return s == "deleting", s })
	if s := c.podState("brief"); s != "running" {
		t.Errorf("brief evicted early: %s", s)
	}
	c.eventually("brief toleration over", func() (bool, string) { s := c.podState("brief"); return s == "deleting", s })
	// back: ready, untainted; what tolerated it forever stayed
	c.heartbeat("n1")
	c.eventually("untainted", func() (bool, string) { s := c.taints("n1"); return s == "True []", s })
	if s := c.podState("stays"); s != "running" {
		t.Errorf("stays: %s", s)
	}
}

func TestNodeTaints(t *testing.T) {
	c := newCluster(t)
	c.node("n1", nil, "", corev1.Taint{Key: "custom", Effect: corev1.TaintEffectNoSchedule})
	n, err := c.client.CoreV1().Nodes().Get(c.ctx, "n1", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionFalse, LastHeartbeatTime: metav1.Now()}}
	if _, err := c.client.CoreV1().Nodes().UpdateStatus(c.ctx, n, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.run("one")
	c.eventually("not-ready taint", func() (bool, string) {
		s := c.taints("n1")
		return len(s) > 30 && s[:5] == "False" && strings.Contains(s, "node.kubernetes.io/not-ready") && strings.Contains(s, "custom"), s
	})
}
