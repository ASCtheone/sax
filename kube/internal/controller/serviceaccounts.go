package controller

import (
	"context"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
)

// DefaultServiceAccount is the account every namespace has, which pods
// that name none run as.
const DefaultServiceAccount = "default"

func init() {
	register(starter{name: "serviceaccounts", start: func(client kubernetes.Interface, f informers.SharedInformerFactory, o Options) (*loop, error) {
		c, err := newServiceAccounts(client, f, o.Logf)
		if err != nil {
			return nil, err
		}
		return c.loop, nil
	}})
}

// serviceAccounts keeps a default ServiceAccount in every active
// namespace, as Kubernetes' serviceaccount controller does.
type serviceAccounts struct {
	client kubernetes.Interface
	nss    corelisters.NamespaceLister
	sas    corelisters.ServiceAccountLister
	*loop
}

func newServiceAccounts(client kubernetes.Interface, f informers.SharedInformerFactory, logf Logf) (*serviceAccounts, error) {
	c := &serviceAccounts{client: client, nss: f.Core().V1().Namespaces().Lister(), sas: f.Core().V1().ServiceAccounts().Lister()}
	c.loop = newLoop("serviceaccounts", logf, c.sync)
	ns := func(obj any) {
		if m := object(obj); m != nil {
			c.q.Add(m.GetName())
		}
	}
	if _, err := f.Core().V1().Namespaces().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: ns, UpdateFunc: func(_, obj any) { ns(obj) },
	}); err != nil {
		return nil, err
	}
	// a deleted default account comes back
	_, err := f.Core().V1().ServiceAccounts().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		DeleteFunc: func(obj any) {
			if m := object(obj); m != nil && m.GetName() == DefaultServiceAccount {
				c.q.Add(m.GetNamespace())
			}
		},
	})
	return c, err
}

func (c *serviceAccounts) sync(ctx context.Context, name string) error {
	ns, err := c.nss.Get(name)
	if apierrors.IsNotFound(err) {
		return nil
	} else if err != nil {
		return err
	}
	if ns.DeletionTimestamp != nil || ns.Status.Phase == corev1.NamespaceTerminating {
		return nil
	}
	if _, err := c.sas.ServiceAccounts(name).Get(DefaultServiceAccount); err == nil {
		return nil
	} else if !apierrors.IsNotFound(err) {
		return err
	}
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: DefaultServiceAccount, Namespace: name}}
	_, err = c.client.CoreV1().ServiceAccounts(name).Create(ctx, sa, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) || apierrors.IsForbidden(err) {
		return nil // there already, or the namespace is going
	}
	return err
}
