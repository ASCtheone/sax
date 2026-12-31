package controller

import (
	"context"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
)

// labelHeadless marks the Endpoints of a headless service, as upstream's.
const labelHeadless = "service.kubernetes.io/headless"

func init() {
	register(starter{name: "endpoints", start: func(client kubernetes.Interface, f informers.SharedInformerFactory, o Options) (*loop, error) {
		c, err := newEndpoints(client, f, o.Logf)
		if err != nil {
			return nil, err
		}
		return c.loop, nil
	}})
}

// endpoints keeps each service with a selector's core/v1 Endpoints: its
// pods' addresses (ready and not) and ports, as Kubernetes' Endpoints
// controller does. They are marked not to be mirrored into slices: the
// EndpointSlice controller makes those.
type endpoints struct {
	*loop
	client kubernetes.Interface
	svcs   corelisters.ServiceLister
	pods   corelisters.PodLister
	eps    corelisters.EndpointsLister
}

func newEndpoints(client kubernetes.Interface, f informers.SharedInformerFactory, logf Logf) (*endpoints, error) {
	c := &endpoints{client: client, svcs: f.Core().V1().Services().Lister(), pods: f.Core().V1().Pods().Lister(),
		eps: f.Core().V1().Endpoints().Lister()}
	c.loop = newLoop("endpoints", logf, c.sync)
	if _, err := f.Core().V1().Services().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: c.add, UpdateFunc: func(_, o any) { c.add(o) }, DeleteFunc: c.add,
	}); err != nil {
		return nil, err
	}
	if _, err := f.Core().V1().Pods().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: c.pod, UpdateFunc: func(old, cur any) { c.pod(old); c.pod(cur) }, DeleteFunc: c.pod,
	}); err != nil {
		return nil, err
	}
	// someone else's edit or delete of a selecting service's Endpoints is
	// put right; others' Endpoints are theirs
	_, err := f.Core().V1().Endpoints().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		UpdateFunc: func(_, o any) { c.endpoints(o) }, DeleteFunc: c.endpoints,
	})
	return c, err
}

// endpoints queues an Endpoints' service, if it has a selector.
func (c *endpoints) endpoints(obj any) {
	m := object(obj)
	if m == nil {
		return
	}
	if svc, err := c.svcs.Services(m.GetNamespace()).Get(m.GetName()); err == nil && len(svc.Spec.Selector) > 0 {
		c.q.Add(key(m))
	}
}

// pod queues the services that select the pod.
func (c *endpoints) pod(obj any) {
	p, ok := object(obj).(*corev1.Pod)
	if !ok {
		return
	}
	svcs, err := c.svcs.Services(p.Namespace).List(labels.Everything())
	if err != nil {
		return
	}
	for _, s := range svcs {
		if len(s.Spec.Selector) > 0 && labels.SelectorFromSet(s.Spec.Selector).Matches(labels.Set(p.Labels)) {
			c.q.Add(p.Namespace + "/" + s.Name)
		}
	}
}

func (c *endpoints) sync(ctx context.Context, key string) error {
	ns, name, err := cache.SplitMetaNamespaceKey(key)
	if err != nil {
		return nil
	}
	api := c.client.CoreV1().Endpoints(ns)
	svc, err := c.svcs.Services(ns).Get(name)
	switch {
	case apierrors.IsNotFound(err): // the service's Endpoints go with it
		if _, err := c.eps.Endpoints(ns).Get(name); err == nil {
			if err := api.Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				return err
			}
		}
		return nil
	case err != nil:
		return err
	case len(svc.Spec.Selector) == 0 || svc.Spec.Type == corev1.ServiceTypeExternalName:
		return nil // its Endpoints are its user's
	}
	pods, err := c.pods.Pods(ns).List(labels.SelectorFromSet(svc.Spec.Selector))
	if err != nil {
		return err
	}
	want := desiredEndpoints(svc, pods)
	cur, err := c.eps.Endpoints(ns).Get(name)
	switch {
	case apierrors.IsNotFound(err):
		_, err := api.Create(ctx, want, metav1.CreateOptions{})
		if apierrors.IsAlreadyExists(err) {
			return nil // the informer catches up and queues it again
		}
		return err
	case err != nil:
		return err
	case apiequality.Semantic.DeepEqual(cur.Subsets, want.Subsets) && apiequality.Semantic.DeepEqual(cur.Labels, want.Labels):
		return nil
	}
	upd := cur.DeepCopy()
	upd.Labels, upd.Subsets = want.Labels, want.Subsets
	_, err = api.Update(ctx, upd, metav1.UpdateOptions{})
	return err
}

// desiredEndpoints are svc's Endpoints for its pods: a subset per set of
// ports the pods resolve its target ports to, its addresses sorted.
func desiredEndpoints(svc *corev1.Service, pods []*corev1.Pod) *corev1.Endpoints {
	lbls := maps.Clone(svc.Labels)
	if lbls == nil {
		lbls = map[string]string{}
	}
	lbls[discoveryv1.LabelSkipMirror] = "true"
	if svc.Spec.ClusterIP == corev1.ClusterIPNone {
		lbls[labelHeadless] = ""
	}
	ep := &corev1.Endpoints{ObjectMeta: metav1.ObjectMeta{Name: svc.Name, Namespace: svc.Namespace, Labels: lbls}}
	bySig := map[string]*corev1.EndpointSubset{}
	var sigs []string
	for _, p := range pods {
		addr, ready, ok := endpointAddress(svc, p)
		if !ok {
			continue
		}
		ports := endpointPorts(svc, p)
		if len(ports) == 0 && len(svc.Spec.Ports) > 0 {
			continue // it serves none of the service's ports
		}
		sig := endpointPortsSignature(ports)
		ss := bySig[sig]
		if ss == nil {
			ss = &corev1.EndpointSubset{Ports: ports}
			bySig[sig] = ss
			sigs = append(sigs, sig)
		}
		if ready {
			ss.Addresses = append(ss.Addresses, addr)
		} else {
			ss.NotReadyAddresses = append(ss.NotReadyAddresses, addr)
		}
	}
	slices.Sort(sigs)
	for _, sig := range sigs {
		ss := bySig[sig]
		sortAddresses(ss.Addresses)
		sortAddresses(ss.NotReadyAddresses)
		ep.Subsets = append(ep.Subsets, *ss)
	}
	return ep
}

// endpointAddress is the pod as an address of svc, and whether it is
// ready (or the service publishes those that aren't); not ok for a pod
// without an IPv4 address, finished, or leaving.
func endpointAddress(svc *corev1.Service, p *corev1.Pod) (corev1.EndpointAddress, bool, bool) {
	e, ok := endpointFor(p)
	if !ok || p.DeletionTimestamp != nil && !svc.Spec.PublishNotReadyAddresses {
		return corev1.EndpointAddress{}, false, false
	}
	addr := corev1.EndpointAddress{IP: p.Status.PodIP,
		TargetRef: &corev1.ObjectReference{Kind: "Pod", Namespace: p.Namespace, Name: p.Name, UID: p.UID}}
	if p.Spec.NodeName != "" {
		node := p.Spec.NodeName
		addr.NodeName = &node
	}
	if p.Spec.Hostname != "" && p.Spec.Subdomain == svc.Name && svc.Namespace == p.Namespace {
		addr.Hostname = p.Spec.Hostname
	}
	return addr, *e.Conditions.Serving || svc.Spec.PublishNotReadyAddresses, true
}

// endpointPorts are svc's ports as the pod serves them.
func endpointPorts(svc *corev1.Service, p *corev1.Pod) []corev1.EndpointPort {
	var out []corev1.EndpointPort
	for _, sp := range svc.Spec.Ports {
		port, ok := targetPort(sp, p)
		if !ok {
			continue
		}
		out = append(out, corev1.EndpointPort{Name: sp.Name, Port: port, Protocol: sp.Protocol, AppProtocol: sp.AppProtocol})
	}
	return out
}

func endpointPortsSignature(ports []corev1.EndpointPort) string {
	var b strings.Builder
	for _, p := range ports {
		b.WriteString(p.Name + "/" + string(p.Protocol) + "/" + strconv.Itoa(int(p.Port)) + ";")
	}
	return b.String()
}

func sortAddresses(addrs []corev1.EndpointAddress) {
	slices.SortFunc(addrs, func(a, b corev1.EndpointAddress) int {
		x, _ := netip.ParseAddr(a.IP)
		y, _ := netip.ParseAddr(b.IP)
		return x.Compare(y)
	})
}
