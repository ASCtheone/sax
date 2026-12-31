package apiserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/uuid"

	"github.com/asc/sax/kube/internal/store"
)

// APIServiceManager is the managed-by label of the kubernetes service's
// EndpointSlice, which the API server keeps.
const APIServiceManager = "apiserver.k.sax.dev"

// EnsureAPIService keeps the kubernetes service in default: the API
// server, at the first cluster IP, port 443, for pods; its endpoints are
// advertise and, with several control-plane servers, the others' (on
// advertise's port).
func (s *Server) EnsureAPIService(advertise netip.AddrPort, others ...netip.Addr) error {
	if !advertise.Addr().Is4() {
		return fmt.Errorf("advertise address %s: must be IPv4", advertise)
	}
	addrs := []netip.Addr{advertise.Addr()}
	for _, a := range others {
		if !a.Is4() {
			return fmt.Errorf("server address %s: must be IPv4", a)
		}
		if !slices.Contains(addrs, a) {
			addrs = append(addrs, a)
		}
	}
	slices.SortFunc(addrs, func(a, b netip.Addr) int { return a.Compare(b) })
	res := s.byGV[servicesGV]["services"]
	key := res.key(metav1.NamespaceDefault, "kubernetes")
	_, err := s.st.Get(key)
	switch {
	case errors.Is(err, store.ErrNotFound):
		svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "kubernetes", Namespace: metav1.NamespaceDefault, UID: uuid.NewUUID(),
			CreationTimestamp: metav1.NewTime(s.now().Truncate(1e9)), Labels: map[string]string{"component": "apiserver", "provider": "kubernetes"}},
			Spec: corev1.ServiceSpec{ClusterIP: s.serviceCIDR.Addr().Next().String(), Ports: []corev1.ServicePort{
				{Name: "https", Port: 443, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromInt32(int32(advertise.Port()))}}}}
		svc.GetObjectKind().SetGroupVersionKind(res.gvk)
		res.prepare(svc, nil)
		if err := s.admitService(svc, nil); err != nil {
			return fmt.Errorf("the kubernetes service: %w", err)
		}
		data, err := encodeStored(svc)
		if err != nil {
			return err
		}
		if _, err := s.st.Create(key, data); err != nil && !errors.Is(err, store.ErrExists) {
			return fmt.Errorf("the kubernetes service: %w", err)
		}
	case err != nil:
		return err
	}
	if err := s.ensureAPISlice(addrs, advertise.Port()); err != nil {
		return err
	}
	return s.ensureAPIEndpoints(addrs, advertise.Port())
}

// ensureAPIEndpoints points the kubernetes service's core/v1 Endpoints
// at addrs, on port, as kube-apiserver's endpoint reconciler does: marked
// not to be mirrored (the server keeps the slice itself).
func (s *Server) ensureAPIEndpoints(addrs []netip.Addr, p uint16) error {
	res := s.byGV[corev1.SchemeGroupVersion]["endpoints"]
	ep := &corev1.Endpoints{ObjectMeta: metav1.ObjectMeta{Name: "kubernetes", Namespace: metav1.NamespaceDefault,
		Labels: map[string]string{discoveryv1.LabelSkipMirror: "true"}},
		Subsets: []corev1.EndpointSubset{{Ports: []corev1.EndpointPort{{Name: "https", Port: int32(p), Protocol: corev1.ProtocolTCP}}}}}
	for _, a := range addrs {
		ep.Subsets[0].Addresses = append(ep.Subsets[0].Addresses, corev1.EndpointAddress{IP: a.String()})
	}
	ep.GetObjectKind().SetGroupVersionKind(res.gvk)
	return s.keepStored(res.key(metav1.NamespaceDefault, "kubernetes"), ep, &corev1.Endpoints{})
}

// storedObject is an object the server keeps itself.
type storedObject interface {
	runtime.Object
	metav1.Object
}

// keepStored stores obj at key, keeping the stored one's UID and creation
// time; unless it is already so. cur is an empty object of obj's type.
func (s *Server) keepStored(key string, obj, cur storedObject) error {
	kv, err := s.st.Get(key)
	if errors.Is(err, store.ErrNotFound) {
		obj.SetUID(uuid.NewUUID())
		obj.SetCreationTimestamp(metav1.NewTime(s.now().Truncate(1e9)))
		data, err := encodeStored(obj)
		if err != nil {
			return err
		}
		_, err = s.st.Create(key, data)
		return err
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(kv.Value, cur); err != nil {
		return err
	}
	obj.SetUID(cur.GetUID())
	obj.SetCreationTimestamp(cur.GetCreationTimestamp())
	data, err := encodeStored(obj)
	if err != nil {
		return err
	}
	if old, _ := encodeStored(cur); string(old) == string(data) {
		return nil
	}
	_, err = s.st.Update(key, data, kv.ModRevision)
	return err
}

// ensureAPISlice points the kubernetes service at addrs, on port.
func (s *Server) ensureAPISlice(addrs []netip.Addr, p uint16) error {
	res := s.byGV[discoveryv1.SchemeGroupVersion]["endpointslices"]
	key := res.key(metav1.NamespaceDefault, "kubernetes")
	name, port, proto, ready := "https", int32(p), corev1.ProtocolTCP, true
	es := &discoveryv1.EndpointSlice{ObjectMeta: metav1.ObjectMeta{Name: "kubernetes", Namespace: metav1.NamespaceDefault,
		Labels: map[string]string{discoveryv1.LabelServiceName: "kubernetes", discoveryv1.LabelManagedBy: APIServiceManager}},
		AddressType: discoveryv1.AddressTypeIPv4,
		Ports:       []discoveryv1.EndpointPort{{Name: &name, Port: &port, Protocol: &proto}}}
	for _, a := range addrs {
		es.Endpoints = append(es.Endpoints, discoveryv1.Endpoint{Addresses: []string{a.String()},
			Conditions: discoveryv1.EndpointConditions{Ready: &ready}})
	}
	es.GetObjectKind().SetGroupVersionKind(res.gvk)
	return s.keepStored(key, es, &discoveryv1.EndpointSlice{})
}
