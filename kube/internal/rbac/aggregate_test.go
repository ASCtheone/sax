package rbac

import (
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestAggregate(t *testing.T) {
	get := rules([]string{"get"}, "", "pods")
	list := rules([]string{"list"}, "", "pods")
	sel := &rbacv1.AggregationRule{ClusterRoleSelectors: []metav1.LabelSelector{
		{MatchLabels: map[string]string{"to": "mine"}},
		{MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "also", Operator: metav1.LabelSelectorOpExists}}},
	}}
	mine := rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "mine", Labels: map[string]string{"to": "mine"}}, AggregationRule: sel}
	roles := []rbacv1.ClusterRole{
		{ObjectMeta: metav1.ObjectMeta{Name: "b", Labels: map[string]string{"to": "mine"}}, Rules: []rbacv1.PolicyRule{list, get}},
		{ObjectMeta: metav1.ObjectMeta{Name: "a", Labels: map[string]string{"also": ""}}, Rules: []rbacv1.PolicyRule{get}},
		{ObjectMeta: metav1.ObjectMeta{Name: "c"}, Rules: []rbacv1.PolicyRule{rules([]string{"*"}, "*", "*")}},
		mine, // itself: left out
	}
	got, err := Aggregate(mine, roles)
	if err != nil {
		t.Fatal(err)
	}
	// a's first (by name), then b's that are new
	if want := []rbacv1.PolicyRule{get, list}; !apiequality.Semantic.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	bad := mine
	bad.AggregationRule = &rbacv1.AggregationRule{ClusterRoleSelectors: []metav1.LabelSelector{
		{MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "x", Operator: "Nope"}}}}}
	if _, err := Aggregate(bad, roles); err == nil {
		t.Fatal("a bad selector: no error")
	}
	if got, _ := Aggregate(rbacv1.ClusterRole{}, roles); got != nil {
		t.Fatalf("no aggregation rule: %v", got)
	}
}
