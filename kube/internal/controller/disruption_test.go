package controller

import (
	"fmt"
	"testing"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

func (c *cluster) pdbStatus(name string, check func(policyv1.PodDisruptionBudgetStatus) bool) {
	c.t.Helper()
	c.eventually(name+" budget", func() (bool, string) {
		p, err := c.client.PolicyV1().PodDisruptionBudgets("default").Get(c.ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, err.Error()
		}
		return p.Status.ObservedGeneration == p.Generation && check(p.Status), fmt.Sprintf("%+v", p.Status)
	})
}

func (c *cluster) createPDB(name string, spec policyv1.PodDisruptionBudgetSpec) {
	c.t.Helper()
	if _, err := c.client.PolicyV1().PodDisruptionBudgets("default").Create(c.ctx,
		&policyv1.PodDisruptionBudget{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: spec}, metav1.CreateOptions{}); err != nil {
		c.t.Fatal(err)
	}
}

func (c *cluster) evict(name string) error {
	return c.client.PolicyV1().Evictions("default").Evict(c.ctx, &policyv1.Eviction{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"}})
}

func TestDisruptionBudget(t *testing.T) {
	c := newCluster(t)
	c.kubelet()
	c.run("one")
	if _, err := c.client.AppsV1().Deployments("default").Create(c.ctx, newDeployment("web", 3, "nginx"), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	sel := &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}
	two := intstr.FromInt32(2)
	c.createPDB("web", policyv1.PodDisruptionBudgetSpec{MinAvailable: &two, Selector: sel})
	c.pdbStatus("web", func(s policyv1.PodDisruptionBudgetStatus) bool {
		return s.CurrentHealthy == 3 && s.DesiredHealthy == 2 && s.ExpectedPods == 3 && s.DisruptionsAllowed == 1
	})
	pods := c.pods("default", map[string]string{"app": "web"})
	if err := c.evict(pods[0].Name); err != nil {
		t.Fatal(err)
	}
	// the budget is spent until the replacement is ready
	if err := c.evict(pods[1].Name); !apierrors.IsTooManyRequests(err) {
		t.Fatalf("second eviction: %v", err)
	}
	c.pdbStatus("web", func(s policyv1.PodDisruptionBudgetStatus) bool {
		return s.CurrentHealthy == 3 && s.DisruptionsAllowed == 1
	})
	if err := c.evict(pods[1].Name); err != nil {
		t.Fatal(err)
	}
}

func TestDisruptionBudgetScale(t *testing.T) {
	c := newCluster(t)
	c.kubelet()
	c.run("one")
	if _, err := c.client.AppsV1().Deployments("default").Create(c.ctx, newDeployment("web", 4, "nginx"), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	sel := &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}
	one, half := intstr.FromInt32(1), intstr.FromString("50%")
	c.createPDB("max", policyv1.PodDisruptionBudgetSpec{MaxUnavailable: &one, Selector: sel})
	c.createPDB("pct", policyv1.PodDisruptionBudgetSpec{MinAvailable: &half, Selector: sel})
	c.pdbStatus("max", func(s policyv1.PodDisruptionBudgetStatus) bool {
		return s.ExpectedPods == 4 && s.DesiredHealthy == 3 && s.DisruptionsAllowed == 1
	})
	c.pdbStatus("pct", func(s policyv1.PodDisruptionBudgetStatus) bool {
		return s.ExpectedPods == 4 && s.DesiredHealthy == 2 && s.DisruptionsAllowed == 2
	})
	// a bare pod has no scale: a percentage can't be counted
	bare := newDeployment("x", 1, "nginx").Spec.Template
	bare.Labels = map[string]string{"app": "bare"}
	if _, err := c.client.CoreV1().Pods("default").Create(c.ctx, podFromTemplate("bare", bare), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.createPDB("bare", policyv1.PodDisruptionBudgetSpec{MaxUnavailable: &one, Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "bare"}}})
	c.pdbStatus("bare", func(s policyv1.PodDisruptionBudgetStatus) bool {
		return s.DisruptionsAllowed == 0 && len(s.Conditions) == 1 && s.Conditions[0].Reason == policyv1.SyncFailedReason
	})
	// no selector: no pods
	c.createPDB("none", policyv1.PodDisruptionBudgetSpec{MinAvailable: &one})
	c.pdbStatus("none", func(s policyv1.PodDisruptionBudgetStatus) bool {
		return s.ExpectedPods == 0 && s.DisruptionsAllowed == 0
	})
}

func podFromTemplate(name string, t corev1.PodTemplateSpec) *corev1.Pod {
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", Labels: t.Labels}, Spec: t.Spec}
}
