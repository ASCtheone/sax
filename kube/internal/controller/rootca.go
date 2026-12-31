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

// RootCAConfigMap is the ConfigMap in every namespace that holds the
// cluster's CA (ca.crt), which pods' service account volumes mount.
const RootCAConfigMap = "kube-root-ca.crt"

func init() {
	register(starter{name: "root-ca-cert-publisher", start: func(client kubernetes.Interface, f informers.SharedInformerFactory, o Options) (*loop, error) {
		c, err := newRootCA(client, f, o.RootCA, o.Logf)
		if err != nil {
			return nil, err
		}
		return c.loop, nil
	}})
}

// rootCA keeps RootCAConfigMap in every active namespace, as
// Kubernetes' root-ca-cert-publisher does; with no CA, it does nothing.
type rootCA struct {
	client kubernetes.Interface
	ca     string
	nss    corelisters.NamespaceLister
	cms    corelisters.ConfigMapLister
	*loop
}

func newRootCA(client kubernetes.Interface, f informers.SharedInformerFactory, ca []byte, logf Logf) (*rootCA, error) {
	c := &rootCA{client: client, ca: string(ca), nss: f.Core().V1().Namespaces().Lister(), cms: f.Core().V1().ConfigMaps().Lister()}
	c.loop = newLoop("root-ca-cert-publisher", logf, c.sync)
	if c.ca == "" {
		return c, nil
	}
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
	cm := func(obj any) {
		if m := object(obj); m != nil && m.GetName() == RootCAConfigMap {
			c.q.Add(m.GetNamespace())
		}
	}
	_, err := f.Core().V1().ConfigMaps().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		UpdateFunc: func(_, obj any) { cm(obj) }, DeleteFunc: cm,
	})
	return c, err
}

func (c *rootCA) sync(ctx context.Context, name string) error {
	ns, err := c.nss.Get(name)
	if apierrors.IsNotFound(err) {
		return nil
	} else if err != nil {
		return err
	}
	if ns.DeletionTimestamp != nil || ns.Status.Phase == corev1.NamespaceTerminating {
		return nil
	}
	want := map[string]string{"ca.crt": c.ca}
	cm, err := c.cms.ConfigMaps(name).Get(RootCAConfigMap)
	switch {
	case apierrors.IsNotFound(err):
		cm = &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: RootCAConfigMap, Namespace: name,
			Annotations: map[string]string{"kubernetes.io/description": "Contains a CA bundle that can be used to verify the kube-apiserver when using internal endpoints such as the internal service IP or kubernetes.default.svc. No other usage is guaranteed across distributions of Kubernetes clusters."}},
			Data: want}
		_, err = c.client.CoreV1().ConfigMaps(name).Create(ctx, cm, metav1.CreateOptions{})
		if apierrors.IsAlreadyExists(err) || apierrors.IsForbidden(err) {
			return nil // there already, or the namespace is going
		}
		return err
	case err != nil:
		return err
	case len(cm.Data) == 1 && cm.Data["ca.crt"] == c.ca:
		return nil
	}
	updated := cm.DeepCopy()
	updated.Data, updated.BinaryData = want, nil
	_, err = c.client.CoreV1().ConfigMaps(name).Update(ctx, updated, metav1.UpdateOptions{})
	if apierrors.IsNotFound(err) || apierrors.IsConflict(err) {
		c.q.AddRateLimited(name)
		return nil
	}
	return err
}
