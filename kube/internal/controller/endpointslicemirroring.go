package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"net/netip"
	"strconv"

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

// MirrorManager is the managed-by label of the EndpointSlices mirrored
// from Endpoints: upstream's, as conformance looks for it.
const MirrorManager = "endpointslicemirroring-controller.k8s.io"

func init() {
	register(starter{name: "endpointslicemirroring", start: func(client kubernetes.Interface, f informers.SharedInformerFactory, o Options) (*loop, error) {
		c, err := newSliceMirroring(client, f, o.Logf)
		if err != nil {
			return nil, err
		}
		return c.loop, nil
	}})
}

// sliceMirroring mirrors the Endpoints of services without a selector
// (written by hand, or by another controller) into EndpointSlices, so
// that services, DNS and the proxy, which read slices, reach them; as
// Kubernetes' EndpointSliceMirroring controller does. Endpoints marked
// endpointslice.kubernetes.io/skip-mirror are not.
type sliceMirroring struct {
	*loop
	client kubernetes.Interface
	svcs   corelisters.ServiceLister
	eps    corelisters.EndpointsLister
	slices discoverylisters.EndpointSliceLister
}

func newSliceMirroring(client kubernetes.Interface, f informers.SharedInformerFactory, logf Logf) (*sliceMirroring, error) {
	c := &sliceMirroring{client: client, svcs: f.Core().V1().Services().Lister(), eps: f.Core().V1().Endpoints().Lister(),
		slices: f.Discovery().V1().EndpointSlices().Lister()}
	c.loop = newLoop("endpointslicemirroring", logf, c.sync)
	h := cache.ResourceEventHandlerFuncs{AddFunc: c.add, UpdateFunc: func(_, o any) { c.add(o) }, DeleteFunc: c.add}
	for _, i := range []cache.SharedIndexInformer{f.Core().V1().Services().Informer(), f.Core().V1().Endpoints().Informer()} {
		if _, err := i.AddEventHandler(h); err != nil {
			return nil, err
		}
	}
	_, err := f.Discovery().V1().EndpointSlices().Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		UpdateFunc: func(_, o any) { c.slice(o) }, DeleteFunc: c.slice,
	})
	return c, err
}

// slice queues a mirrored slice's Endpoints, to put it right.
func (c *sliceMirroring) slice(obj any) {
	if es, ok := object(obj).(*discoveryv1.EndpointSlice); ok && es.Labels[discoveryv1.LabelManagedBy] == MirrorManager {
		c.q.Add(es.Namespace + "/" + es.Labels[discoveryv1.LabelServiceName])
	}
}

func (c *sliceMirroring) sync(ctx context.Context, key string) error {
	ns, name, err := cache.SplitMetaNamespaceKey(key)
	if err != nil {
		return nil
	}
	have, err := c.slices.EndpointSlices(ns).List(labels.SelectorFromSet(labels.Set{
		discoveryv1.LabelServiceName: name, discoveryv1.LabelManagedBy: MirrorManager}))
	if err != nil {
		return err
	}
	want, err := c.desired(ns, name)
	if err != nil {
		return err
	}
	return applySlices(ctx, c.client, ns, have, want)
}

// desired are the slices the service's Endpoints mirror into: none
// unless both are there, the service has no selector and the Endpoints
// aren't marked to skip.
func (c *sliceMirroring) desired(ns, name string) ([]*discoveryv1.EndpointSlice, error) {
	svc, err := c.svcs.Services(ns).Get(name)
	if apierrors.IsNotFound(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	ep, err := c.eps.Endpoints(ns).Get(name)
	if apierrors.IsNotFound(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if len(svc.Spec.Selector) > 0 || ep.Labels[discoveryv1.LabelSkipMirror] == "true" {
		return nil, nil
	}
	return mirroredSlices(svc, ep), nil
}

// mirroredSlices are the Endpoints' subsets as slices: one per subset
// and address family, ready addresses ready and the others not.
func mirroredSlices(svc *corev1.Service, ep *corev1.Endpoints) []*discoveryv1.EndpointSlice {
	var out []*discoveryv1.EndpointSlice
	for i, ss := range ep.Subsets {
		ports := make([]discoveryv1.EndpointPort, 0, len(ss.Ports))
		for _, p := range ss.Ports {
			name, port, proto := p.Name, p.Port, p.Protocol
			if proto == "" {
				proto = corev1.ProtocolTCP
			}
			ports = append(ports, discoveryv1.EndpointPort{Name: &name, Port: &port, Protocol: &proto, AppProtocol: p.AppProtocol})
		}
		byType := map[discoveryv1.AddressType]*discoveryv1.EndpointSlice{}
		for _, list := range []struct {
			addrs []corev1.EndpointAddress
			ready bool
		}{{ss.Addresses, true}, {ss.NotReadyAddresses, false}} {
			for _, a := range list.addrs {
				ip, err := netip.ParseAddr(a.IP)
				if err != nil {
					continue // upstream skips invalid addresses too
				}
				typ := discoveryv1.AddressTypeIPv4
				if !ip.Is4() {
					typ = discoveryv1.AddressTypeIPv6
				}
				es := byType[typ]
				if es == nil {
					es = mirroredSlice(svc, ep, i, typ, ports)
					byType[typ] = es
					out = append(out, es)
				}
				es.Endpoints = append(es.Endpoints, mirroredEndpoint(a, list.ready))
			}
		}
	}
	return out
}

func mirroredSlice(svc *corev1.Service, ep *corev1.Endpoints, subset int, typ discoveryv1.AddressType, ports []discoveryv1.EndpointPort) *discoveryv1.EndpointSlice {
	lbls := maps.Clone(ep.Labels)
	if lbls == nil {
		lbls = map[string]string{}
	}
	lbls[discoveryv1.LabelServiceName], lbls[discoveryv1.LabelManagedBy] = svc.Name, MirrorManager
	sum := sha256.Sum256([]byte(string(typ) + "/" + strconv.Itoa(subset)))
	yes := true
	return &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{
			Name: svc.Name + "-" + hex.EncodeToString(sum[:])[:5], Namespace: svc.Namespace, Labels: lbls,
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "v1", Kind: "Service", Name: svc.Name, UID: svc.UID,
				Controller: &yes, BlockOwnerDeletion: &yes}},
		},
		AddressType: typ,
		Endpoints:   []discoveryv1.Endpoint{},
		Ports:       ports,
	}
}

func mirroredEndpoint(a corev1.EndpointAddress, ready bool) discoveryv1.Endpoint {
	e := discoveryv1.Endpoint{Addresses: []string{a.IP}, Conditions: discoveryv1.EndpointConditions{Ready: &ready}}
	if a.Hostname != "" {
		h := a.Hostname
		e.Hostname = &h
	}
	if a.NodeName != nil {
		n := *a.NodeName
		e.NodeName = &n
	}
	if a.TargetRef != nil {
		ref := *a.TargetRef
		e.TargetRef = &ref
	}
	return e
}
