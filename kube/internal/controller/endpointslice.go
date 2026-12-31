package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/netip"
	"reflect"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	corelisters "k8s.io/client-go/listers/core/v1"
	discoverylisters "k8s.io/client-go/listers/discovery/v1"
	"k8s.io/client-go/tools/cache"
)

// SliceManager is the managed-by label of the EndpointSlices sax k makes:
// upstream's, as conformance (and tools) look for it.
const SliceManager = "endpointslice-controller.k8s.io"

// legacySliceManager is the label earlier versions gave them: still
// theirs, replaced on the next sync.
const legacySliceManager = "endpointslice-controller.k.sax.dev"

// ownSlice is whether es is one the controller made.
func ownSlice(es *discoveryv1.EndpointSlice) bool {
	m := es.Labels[discoveryv1.LabelManagedBy]
	return m == SliceManager || m == legacySliceManager
}

// endpointSlices keeps each service's EndpointSlices: its pods' addresses
// and ports, as Kubernetes' EndpointSlice controller does.
type endpointSlices struct {
	*loop
	client kubernetes.Interface
	svcs   corelisters.ServiceLister
	pods   corelisters.PodLister
	slices discoverylisters.EndpointSliceLister
}

func newEndpointSlices(client kubernetes.Interface, f informers.SharedInformerFactory, logf Logf) (*endpointSlices, error) {
	c := &endpointSlices{client: client, svcs: f.Core().V1().Services().Lister(), pods: f.Core().V1().Pods().Lister(),
		slices: f.Discovery().V1().EndpointSlices().Lister()}
	c.loop = newLoop("endpointslice", logf, c.sync)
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
	_, err := f.Discovery().V1().EndpointSlices().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		UpdateFunc: func(_, o any) { c.slice(o) }, DeleteFunc: c.slice,
	})
	return c, err
}

// pod queues the services that select the pod.
func (c *endpointSlices) pod(obj any) {
	p, ok := obj.(*corev1.Pod)
	if !ok {
		if t, ok := obj.(cache.DeletedFinalStateUnknown); ok {
			p, _ = t.Obj.(*corev1.Pod)
		}
	}
	if p == nil {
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

// slice queues a changed or deleted slice's service, to put it right.
func (c *endpointSlices) slice(obj any) {
	es, ok := obj.(*discoveryv1.EndpointSlice)
	if !ok {
		if t, ok := obj.(cache.DeletedFinalStateUnknown); ok {
			es, _ = t.Obj.(*discoveryv1.EndpointSlice)
		}
	}
	if es != nil && ownSlice(es) {
		c.q.Add(es.Namespace + "/" + es.Labels[discoveryv1.LabelServiceName])
	}
}

func (c *endpointSlices) sync(ctx context.Context, key string) error {
	ns, name, err := cache.SplitMetaNamespaceKey(key)
	if err != nil {
		return nil
	}
	all, err := c.slices.EndpointSlices(ns).List(labels.SelectorFromSet(labels.Set{
		discoveryv1.LabelServiceName: name}))
	if err != nil {
		return err
	}
	have := slices.DeleteFunc(all, func(es *discoveryv1.EndpointSlice) bool { return !ownSlice(es) })
	var want []*discoveryv1.EndpointSlice
	svc, err := c.svcs.Services(ns).Get(name)
	switch {
	case apierrors.IsNotFound(err):
	case err != nil:
		return err
	case len(svc.Spec.Selector) > 0 && svc.Spec.Type != corev1.ServiceTypeExternalName:
		pods, err := c.pods.Pods(ns).List(labels.SelectorFromSet(svc.Spec.Selector))
		if err != nil {
			return err
		}
		want = desiredSlices(svc, pods)
	}
	return applySlices(ctx, c.client, ns, have, want)
}

// applySlices makes a service's slices want, of those it has.
func applySlices(ctx context.Context, client kubernetes.Interface, ns string, have, want []*discoveryv1.EndpointSlice) error {
	api := client.DiscoveryV1().EndpointSlices(ns)
	byName := map[string]*discoveryv1.EndpointSlice{}
	for _, es := range have {
		byName[es.Name] = es
	}
	for _, w := range want {
		cur, ok := byName[w.Name]
		delete(byName, w.Name)
		switch {
		case !ok:
			if _, err := api.Create(ctx, w, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
				return err
			}
		case !sameSlice(cur, w):
			upd := cur.DeepCopy()
			upd.Labels, upd.OwnerReferences, upd.Endpoints, upd.Ports = w.Labels, w.OwnerReferences, w.Endpoints, w.Ports
			if _, err := api.Update(ctx, upd, metav1.UpdateOptions{}); err != nil {
				return err
			}
		}
	}
	for name := range byName {
		if err := api.Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

func sameSlice(a, b *discoveryv1.EndpointSlice) bool {
	return reflect.DeepEqual(a.Labels, b.Labels) && reflect.DeepEqual(a.OwnerReferences, b.OwnerReferences) &&
		reflect.DeepEqual(a.Endpoints, b.Endpoints) && reflect.DeepEqual(a.Ports, b.Ports)
}

// desiredSlices are svc's slices for its pods: one per set of ports the
// pods resolve its target ports to (named ports may differ by pod); one
// without endpoints if no pod has an address.
func desiredSlices(svc *corev1.Service, pods []*corev1.Pod) []*discoveryv1.EndpointSlice {
	groups := map[string]*discoveryv1.EndpointSlice{}
	for _, p := range pods {
		ep, ok := endpointFor(p)
		if !ok {
			continue
		}
		if p.Spec.Hostname != "" && p.Spec.Subdomain == svc.Name { // <hostname>.<svc>.<ns>.svc
			hostname := p.Spec.Hostname
			ep.Hostname = &hostname
		}
		ports := slicePorts(svc, p)
		sig := portsSignature(ports)
		es := groups[sig]
		if es == nil {
			es = newSlice(svc, sig, ports)
			groups[sig] = es
		}
		es.Endpoints = append(es.Endpoints, ep)
	}
	if len(groups) == 0 {
		ports := slicePorts(svc, nil)
		return []*discoveryv1.EndpointSlice{newSlice(svc, portsSignature(ports), ports)}
	}
	var out []*discoveryv1.EndpointSlice
	for _, es := range groups {
		slices.SortFunc(es.Endpoints, func(a, b discoveryv1.Endpoint) int {
			x, _ := netip.ParseAddr(a.Addresses[0])
			y, _ := netip.ParseAddr(b.Addresses[0])
			return x.Compare(y)
		})
		out = append(out, es)
	}
	slices.SortFunc(out, func(a, b *discoveryv1.EndpointSlice) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func newSlice(svc *corev1.Service, sig string, ports []discoveryv1.EndpointPort) *discoveryv1.EndpointSlice {
	sum := sha256.Sum256([]byte(sig))
	yes := true
	return &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{
			Name: svc.Name + "-" + hex.EncodeToString(sum[:])[:5], Namespace: svc.Namespace,
			Labels: map[string]string{discoveryv1.LabelServiceName: svc.Name, discoveryv1.LabelManagedBy: SliceManager},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "v1", Kind: "Service", Name: svc.Name, UID: svc.UID,
				Controller: &yes, BlockOwnerDeletion: &yes}},
		},
		AddressType: discoveryv1.AddressTypeIPv4,
		Endpoints:   []discoveryv1.Endpoint{},
		Ports:       ports,
	}
}

// endpointFor is the pod as an endpoint, if it has an address and isn't
// finished.
func endpointFor(p *corev1.Pod) (discoveryv1.Endpoint, bool) {
	if p.Status.PodIP == "" || p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
		return discoveryv1.Endpoint{}, false
	}
	if ip, err := netip.ParseAddr(p.Status.PodIP); err != nil || !ip.Is4() {
		return discoveryv1.Endpoint{}, false
	}
	ready := false
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			ready = c.Status == corev1.ConditionTrue
		}
	}
	terminating := p.DeletionTimestamp != nil
	serving, readyNow := ready, ready && !terminating
	node := p.Spec.NodeName
	ep := discoveryv1.Endpoint{
		Addresses:  []string{p.Status.PodIP},
		Conditions: discoveryv1.EndpointConditions{Ready: &readyNow, Serving: &serving, Terminating: &terminating},
		TargetRef:  &corev1.ObjectReference{Kind: "Pod", Namespace: p.Namespace, Name: p.Name, UID: p.UID},
	}
	if node != "" {
		ep.NodeName = &node
	}
	return ep, true
}

// slicePorts are the service's ports as the pod serves them; for no pod,
// those with a number for a target.
func slicePorts(svc *corev1.Service, p *corev1.Pod) []discoveryv1.EndpointPort {
	out := []discoveryv1.EndpointPort{}
	for _, sp := range svc.Spec.Ports {
		port, ok := targetPort(sp, p)
		if !ok {
			continue
		}
		name, proto := sp.Name, sp.Protocol
		ep := discoveryv1.EndpointPort{Name: &name, Port: &port, Protocol: &proto}
		if sp.AppProtocol != nil {
			app := *sp.AppProtocol
			ep.AppProtocol = &app
		}
		out = append(out, ep)
	}
	return out
}

// targetPort is the pod's port for a service port: its number, or the
// pod's container port by that name.
func targetPort(sp corev1.ServicePort, p *corev1.Pod) (int32, bool) {
	if sp.TargetPort.StrVal == "" {
		port := sp.TargetPort.IntVal
		if port == 0 {
			port = sp.Port
		}
		return port, true
	}
	if p == nil {
		return 0, false
	}
	for _, c := range p.Spec.Containers {
		for _, cp := range c.Ports {
			proto := cp.Protocol
			if proto == "" {
				proto = corev1.ProtocolTCP
			}
			if cp.Name == sp.TargetPort.StrVal && proto == sp.Protocol {
				return cp.ContainerPort, true
			}
		}
	}
	return 0, false
}

func portsSignature(ports []discoveryv1.EndpointPort) string {
	var b strings.Builder
	for _, p := range ports {
		fmt.Fprintf(&b, "%s/%s/%d;", *p.Name, *p.Protocol, *p.Port)
	}
	return b.String()
}
