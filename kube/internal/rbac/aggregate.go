package rbac

import (
	"fmt"
	"sort"

	rbacv1 "k8s.io/api/rbac/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

// Aggregate is the rules an aggregated ClusterRole gets: those of the
// roles its aggregationRule selects (itself aside), in the roles' name
// order, each once, as Kubernetes' aggregation controller makes them.
// Nil when the role isn't aggregated.
func Aggregate(role rbacv1.ClusterRole, roles []rbacv1.ClusterRole) ([]rbacv1.PolicyRule, error) {
	if role.AggregationRule == nil {
		return nil, nil
	}
	var sels []labels.Selector
	for _, ls := range role.AggregationRule.ClusterRoleSelectors {
		sel, err := metav1.LabelSelectorAsSelector(&ls)
		if err != nil {
			return nil, fmt.Errorf("clusterrole %s: aggregationRule: %w", role.Name, err)
		}
		sels = append(sels, sel)
	}
	sorted := append([]rbacv1.ClusterRole(nil), roles...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	out := []rbacv1.PolicyRule{}
	for _, r := range sorted {
		if r.Name == role.Name || !anyMatches(sels, r.Labels) {
			continue
		}
		for _, rule := range r.Rules {
			if !containsRule(out, rule) {
				out = append(out, rule)
			}
		}
	}
	return out, nil
}

func anyMatches(sels []labels.Selector, l map[string]string) bool {
	for _, s := range sels {
		if s.Matches(labels.Set(l)) {
			return true
		}
	}
	return false
}

func containsRule(rules []rbacv1.PolicyRule, r rbacv1.PolicyRule) bool {
	for _, have := range rules {
		if apiequality.Semantic.DeepEqual(have, r) {
			return true
		}
	}
	return false
}
