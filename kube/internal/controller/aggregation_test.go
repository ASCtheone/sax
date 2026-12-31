package controller

import (
	"fmt"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestClusterRoleAggregation(t *testing.T) {
	c := newCluster(t)
	defer c.run("a")()
	roles := c.client.RbacV1().ClusterRoles()
	agg := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "monitoring"},
		AggregationRule: &rbacv1.AggregationRule{ClusterRoleSelectors: []metav1.LabelSelector{{MatchLabels: map[string]string{"to-monitoring": "true"}}}}}
	if _, err := roles.Create(c.ctx, agg, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	get := rbacv1.PolicyRule{Verbs: []string{"get"}, APIGroups: []string{""}, Resources: []string{"pods"}}
	part := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "monitoring-pods", Labels: map[string]string{"to-monitoring": "true"}},
		Rules: []rbacv1.PolicyRule{get}}
	if _, err := roles.Create(c.ctx, part, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	rulesOf := func(n int) func() (bool, string) {
		return func() (bool, string) {
			r, err := roles.Get(c.ctx, "monitoring", metav1.GetOptions{})
			if err != nil {
				return false, err.Error()
			}
			return len(r.Rules) == n, fmt.Sprintf("monitoring has %d rules: %v", n, r.Rules)
		}
	}
	c.eventually("the part's rule aggregated", rulesOf(1))
	// a change to a part changes the whole; a part taken away goes
	part.Rules = append(part.Rules, rbacv1.PolicyRule{Verbs: []string{"list"}, APIGroups: []string{""}, Resources: []string{"pods"}})
	if _, err := roles.Update(c.ctx, part, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("the new rule aggregated", rulesOf(2))
	if err := roles.Delete(c.ctx, "monitoring-pods", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("the part's rules gone", rulesOf(0))
	// a rule written by hand is put back
	r, err := roles.Get(c.ctx, "monitoring", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	r.Rules = []rbacv1.PolicyRule{get}
	if _, err := roles.Update(c.ctx, r, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	c.eventually("the hand-written rule dropped", rulesOf(0))
}
