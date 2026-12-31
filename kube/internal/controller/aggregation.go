package controller

import (
	"context"

	rbacv1 "k8s.io/api/rbac/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	rbaclisters "k8s.io/client-go/listers/rbac/v1"
	"k8s.io/client-go/tools/cache"

	"github.com/asc/sax/kube/internal/rbac"
)

func init() {
	register(starter{name: "clusterrole-aggregation", start: func(client kubernetes.Interface, f informers.SharedInformerFactory, o Options) (*loop, error) {
		c, err := newAggregation(client, f, o.Logf)
		if err != nil {
			return nil, err
		}
		return c.loop, nil
	}})
}

// aggregation fills each ClusterRole that has an aggregationRule with
// the rules of the ClusterRoles it selects (admin, edit and view), as
// Kubernetes' clusterrole-aggregation controller does.
type aggregation struct {
	client kubernetes.Interface
	roles  rbaclisters.ClusterRoleLister
	*loop
}

func newAggregation(client kubernetes.Interface, f informers.SharedInformerFactory, logf Logf) (*aggregation, error) {
	c := &aggregation{client: client, roles: f.Rbac().V1().ClusterRoles().Lister()}
	c.loop = newLoop("clusterrole-aggregation", logf, c.sync)
	// any role may be part of an aggregated one: look at them all
	all := func(any) {
		roles, err := c.roles.List(labels.Everything())
		if err != nil {
			return
		}
		for _, r := range roles {
			if r.AggregationRule != nil {
				c.q.Add(r.Name)
			}
		}
	}
	_, err := f.Rbac().V1().ClusterRoles().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: all, UpdateFunc: func(_, obj any) { all(obj) }, DeleteFunc: all,
	})
	return c, err
}

func (c *aggregation) sync(ctx context.Context, name string) error {
	role, err := c.roles.Get(name)
	if apierrors.IsNotFound(err) {
		return nil
	} else if err != nil {
		return err
	}
	all, err := c.roles.List(labels.Everything())
	if err != nil {
		return err
	}
	roles := make([]rbacv1.ClusterRole, len(all))
	for i, r := range all {
		roles[i] = *r
	}
	rules, err := rbac.Aggregate(*role, roles)
	if err != nil || rules == nil || apiequality.Semantic.DeepEqual(rules, role.Rules) ||
		(len(rules) == 0 && len(role.Rules) == 0) {
		return err
	}
	updated := role.DeepCopy()
	updated.Rules = rules
	_, err = c.client.RbacV1().ClusterRoles().Update(ctx, updated, metav1.UpdateOptions{})
	if apierrors.IsNotFound(err) || apierrors.IsConflict(err) {
		c.q.AddRateLimited(name) // changed meanwhile: look again
		return nil
	}
	return err
}
