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
	return s.ensureAPISlice(addrs, advertise.Port())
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
	kv, err := s.st.Get(key)
	if errors.Is(err, store.ErrNotFound) {
		es.UID, es.CreationTimestamp = uuid.NewUUID(), metav1.NewTime(s.now().Truncate(1e9))
		data, err := encodeStored(es)
		if err != nil {
			return err
		}
		_, err = s.st.Create(key, data)
		return err
	}
	if err != nil {
		return err
	}
	var cur discoveryv1.EndpointSlice
	if err := json.Unmarshal(kv.Value, &cur); err != nil {
		return err
	}
	es.UID, es.CreationTimestamp = cur.UID, cur.CreationTimestamp
	data, err := encodeStored(es)
	if err != nil {
		return err
	}
	if old, _ := encodeStored(&cur); string(old) == string(data) {
		return nil
	}
	_, err = s.st.Update(key, data, kv.ModRevision)
	return err
}
