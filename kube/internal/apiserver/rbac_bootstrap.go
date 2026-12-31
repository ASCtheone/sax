package apiserver

import (
	"fmt"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/component-helpers/auth/rbac/reconciliation"

	"github.com/asc/sax/kube/internal/rbac"
)

// reconcileAttempts bounds retries after another server's write got in
// between (each control-plane server reconciles at its start).
const reconcileAttempts = 3

// reconcileBootstrapPolicy creates the bootstrap roles and bindings, and
// puts back what they lost (rules, aggregation selectors, subjects),
// keeping what was added and leaving those annotated
// rbac.authorization.kubernetes.io/autoupdate=false alone: Kubernetes'
// own reconciliation, from component-helpers.
func (s *Server) reconcileBootstrapPolicy() error {
	roles := clusterRoleStore{s: s, res: s.byGV[rbacv1.SchemeGroupVersion]["clusterroles"]}
	for _, r := range rbac.ClusterRoles() {
		o := reconciliation.ReconcileRoleOptions{Role: reconciliation.ClusterRoleRuleOwner{ClusterRole: &r}, Client: roles, Confirm: true,
			// k5.10 narrowed the node role: a cluster from before loses
			// what the Node authorizer now limits
			RemoveExtraPermissions: r.Name == rbac.NodeRole}
		if err := retryConflicts(func() error { _, err := o.Run(); return err }); err != nil {
			return fmt.Errorf("rbac: reconcile clusterrole %s: %w", r.Name, err)
		}
	}
	bindings := clusterRoleBindingStore{s: s, res: s.byGV[rbacv1.SchemeGroupVersion]["clusterrolebindings"]}
	for _, b := range rbac.ClusterRoleBindings() {
		o := reconciliation.ReconcileRoleBindingOptions{RoleBinding: reconciliation.ClusterRoleBindingAdapter{ClusterRoleBinding: &b},
			Client: bindings, Confirm: true}
		if err := retryConflicts(func() error { _, err := o.Run(); return err }); err != nil {
			return fmt.Errorf("rbac: reconcile clusterrolebinding %s: %w", b.Name, err)
		}
	}
	return nil
}

func retryConflicts(f func() error) error {
	var err error
	for range reconcileAttempts {
		if err = f(); !apierrors.IsConflict(err) {
			return err
		}
	}
	return err
}

// clusterRoleStore is reconciliation's client for ClusterRoles, on the
// store.
type clusterRoleStore struct {
	s   *Server
	res *resource
}

func (c clusterRoleStore) Get(_, name string) (reconciliation.RuleOwner, error) {
	obj, err := c.s.getStored(c.res, "", name)
	if err != nil {
		return nil, err
	}
	return reconciliation.ClusterRoleRuleOwner{ClusterRole: obj.(*rbacv1.ClusterRole)}, nil
}

func (c clusterRoleStore) Create(in reconciliation.RuleOwner) (reconciliation.RuleOwner, error) {
	obj, err := c.s.createStored(c.res, in.GetObject())
	if err != nil {
		return nil, err
	}
	return reconciliation.ClusterRoleRuleOwner{ClusterRole: obj.(*rbacv1.ClusterRole)}, nil
}

func (c clusterRoleStore) Update(in reconciliation.RuleOwner) (reconciliation.RuleOwner, error) {
	obj, err := c.s.updateStored(c.res, in.GetObject())
	if err != nil {
		return nil, err
	}
	return reconciliation.ClusterRoleRuleOwner{ClusterRole: obj.(*rbacv1.ClusterRole)}, nil
}

// clusterRoleBindingStore is reconciliation's client for
// ClusterRoleBindings, on the store.
type clusterRoleBindingStore struct {
	s   *Server
	res *resource
}

func (c clusterRoleBindingStore) Get(_, name string) (reconciliation.RoleBinding, error) {
	obj, err := c.s.getStored(c.res, "", name)
	if err != nil {
		return nil, err
	}
	return reconciliation.ClusterRoleBindingAdapter{ClusterRoleBinding: obj.(*rbacv1.ClusterRoleBinding)}, nil
}

func (c clusterRoleBindingStore) Create(in reconciliation.RoleBinding) (reconciliation.RoleBinding, error) {
	obj, err := c.s.createStored(c.res, in.GetObject())
	if err != nil {
		return nil, err
	}
	return reconciliation.ClusterRoleBindingAdapter{ClusterRoleBinding: obj.(*rbacv1.ClusterRoleBinding)}, nil
}

func (c clusterRoleBindingStore) Update(in reconciliation.RoleBinding) (reconciliation.RoleBinding, error) {
	obj, err := c.s.updateStored(c.res, in.GetObject())
	if err != nil {
		return nil, err
	}
	return reconciliation.ClusterRoleBindingAdapter{ClusterRoleBinding: obj.(*rbacv1.ClusterRoleBinding)}, nil
}

// Delete is for a binding whose role changed: reconciliation deletes and
// recreates it.
func (c clusterRoleBindingStore) Delete(_, name string, _ types.UID) error {
	return c.s.deleteStored(c.res, "", name)
}
