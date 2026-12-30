package controller

import (
	"context"
	"slices"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	corelisters "k8s.io/client-go/listers/core/v1"
	networkinglisters "k8s.io/client-go/listers/networking/v1"
	"k8s.io/client-go/tools/cache"

	"github.com/asc/sax/kube/internal/apiserver"
)

// ingressStatus keeps the status of each Ingress of the built-in class:
// the addresses of the ready nodes, which all serve it.
type ingressStatus struct {
	client  kubernetes.Interface
	ings    networkinglisters.IngressLister
	classes networkinglisters.IngressClassLister
	nodes   corelisters.NodeLister
	*loop
}

func newIngressStatus(client kubernetes.Interface, f informers.SharedInformerFactory, logf Logf) (*ingressStatus, error) {
	c := &ingressStatus{client: client, ings: f.Networking().V1().Ingresses().Lister(), classes: f.Networking().V1().IngressClasses().Lister(),
		nodes: f.Core().V1().Nodes().Lister()}
	c.loop = newLoop("ingress-status", logf, c.sync)
	one := func(obj any) {
		if m := object(obj); m != nil {
			c.q.Add(m.GetNamespace() + "/" + m.GetName())
		}
	}
	if _, err := f.Networking().V1().Ingresses().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: one, UpdateFunc: func(_, obj any) { one(obj) },
	}); err != nil {
		return nil, err
	}
	all := func(any) {
		ings, _ := c.ings.List(labels.Everything())
		for _, i := range ings {
			one(i)
		}
	}
	h := cache.ResourceEventHandlerFuncs{AddFunc: all, UpdateFunc: func(_, obj any) { all(obj) }, DeleteFunc: all}
	if _, err := f.Networking().V1().IngressClasses().Informer().AddEventHandler(h); err != nil {
		return nil, err
	}
	_, err := f.Core().V1().Nodes().Informer().AddEventHandler(h)
	return c, err
}

func (c *ingressStatus) sync(ctx context.Context, k string) error {
	ns, name, err := cache.SplitMetaNamespaceKey(k)
	if err != nil {
		return nil
	}
	ing, err := c.ings.Ingresses(ns).Get(name)
	if apierrors.IsNotFound(err) {
		return nil
	} else if err != nil {
		return err
	}
	if ing.Spec.IngressClassName == nil {
		return nil
	}
	class, err := c.classes.Get(*ing.Spec.IngressClassName)
	if err != nil || class.Spec.Controller != apiserver.IngressController {
		return nil // another controller's
	}
	want, err := c.addresses()
	if err != nil {
		return err
	}
	if apiequality.Semantic.DeepEqual(ing.Status.LoadBalancer.Ingress, want) {
		return nil
	}
	upd := ing.DeepCopy()
	upd.Status.LoadBalancer.Ingress = want
	_, err = c.client.NetworkingV1().Ingresses(ns).UpdateStatus(ctx, upd, metav1.UpdateOptions{})
	if apierrors.IsNotFound(err) || apierrors.IsConflict(err) {
		return nil // gone, or changed: queued again
	}
	return err
}

// addresses are the ready nodes' internal IPs, sorted.
func (c *ingressStatus) addresses() ([]networkingv1.IngressLoadBalancerIngress, error) {
	nodes, err := c.nodes.List(labels.Everything())
	if err != nil {
		return nil, err
	}
	var ips []string
	for _, n := range nodes {
		if !nodeReady(n) || n.Spec.Unschedulable {
			continue
		}
		for _, a := range n.Status.Addresses {
			if a.Type == corev1.NodeInternalIP {
				ips = append(ips, a.Address)
				break
			}
		}
	}
	slices.Sort(ips)
	var out []networkingv1.IngressLoadBalancerIngress
	for _, ip := range ips {
		out = append(out, networkingv1.IngressLoadBalancerIngress{IP: ip})
	}
	return out, nil
}
