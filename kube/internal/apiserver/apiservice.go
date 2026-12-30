package apiserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"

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
// server, at the first cluster IP, port 443, for pods; its endpoint is
// advertise.
func (s *Server) EnsureAPIService(advertise netip.AddrPort) error {
	if !advertise.Addr().Is4() {
		return fmt.Errorf("advertise address %s: must be IPv4", advertise)
	}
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
	return s.ensureAPISlice(advertise)
}

// ensureAPISlice points the kubernetes service at advertise.
func (s *Server) ensureAPISlice(advertise netip.AddrPort) error {
	res := s.byGV[discoveryv1.SchemeGroupVersion]["endpointslices"]
	key := res.key(metav1.NamespaceDefault, "kubernetes")
	name, port, proto, ready := "https", int32(advertise.Port()), corev1.ProtocolTCP, true
	es := &discoveryv1.EndpointSlice{ObjectMeta: metav1.ObjectMeta{Name: "kubernetes", Namespace: metav1.NamespaceDefault,
		Labels: map[string]string{discoveryv1.LabelServiceName: "kubernetes", discoveryv1.LabelManagedBy: APIServiceManager}},
		AddressType: discoveryv1.AddressTypeIPv4,
		Endpoints:   []discoveryv1.Endpoint{{Addresses: []string{advertise.Addr().String()}, Conditions: discoveryv1.EndpointConditions{Ready: &ready}}},
		Ports:       []discoveryv1.EndpointPort{{Name: &name, Port: &port, Protocol: &proto}}}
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
