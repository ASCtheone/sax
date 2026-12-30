package apiserver

import (
	"fmt"
	"net/netip"
	"strings"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// maxSliceEndpoints is how many endpoints a slice holds, as Kubernetes'.
const maxSliceEndpoints = 1000

var addressTypes = sets.New(discoveryv1.AddressTypeIPv4, discoveryv1.AddressTypeIPv6, discoveryv1.AddressTypeFQDN)

func endpointSlices() *resource {
	return &resource{
		gvk:    discoveryv1.SchemeGroupVersion.WithKind("EndpointSlice"),
		plural: "endpointslices", singular: "endpointslice", namespaced: true,
		newObj:    func() runtime.Object { return &discoveryv1.EndpointSlice{} },
		validName: apivalidation.NameIsDNSSubdomain,
		prepare: func(obj, _ runtime.Object) {
			es := obj.(*discoveryv1.EndpointSlice)
			for i := range es.Ports {
				if es.Ports[i].Protocol == nil {
					tcp := corev1.ProtocolTCP
					es.Ports[i].Protocol = &tcp
				}
			}
		},
		validate: func(obj, old runtime.Object) field.ErrorList {
			return validateSlice(obj.(*discoveryv1.EndpointSlice), old)
		},
		columns: []metav1.TableColumnDefinition{
			{Name: "AddressType", Type: "string", Description: "The kind of its addresses."},
			{Name: "Ports", Type: "string", Description: "Its ports."},
			{Name: "Endpoints", Type: "string", Description: "Its addresses."},
		},
		cells: func(obj runtime.Object) []any {
			es := obj.(*discoveryv1.EndpointSlice)
			return []any{string(es.AddressType), slicePorts(es), sliceEndpoints(es)}
		},
	}
}

func validateSlice(es *discoveryv1.EndpointSlice, old runtime.Object) field.ErrorList {
	var errs field.ErrorList
	if !addressTypes.Has(es.AddressType) {
		errs = append(errs, field.NotSupported(field.NewPath("addressType"), es.AddressType, sets.List(addressTypes)))
	}
	if o, ok := old.(*discoveryv1.EndpointSlice); ok && o.AddressType != es.AddressType {
		errs = append(errs, field.Invalid(field.NewPath("addressType"), es.AddressType, "field is immutable"))
	}
	if len(es.Endpoints) > maxSliceEndpoints {
		errs = append(errs, field.TooMany(field.NewPath("endpoints"), len(es.Endpoints), maxSliceEndpoints))
	}
	for i, ep := range es.Endpoints {
		p := field.NewPath("endpoints").Index(i).Child("addresses")
		if len(ep.Addresses) == 0 || len(ep.Addresses) > 100 {
			errs = append(errs, field.Invalid(p, len(ep.Addresses), "must have between 1 and 100 addresses"))
		}
		for j, a := range ep.Addresses {
			var msgs []string
			switch es.AddressType {
			case discoveryv1.AddressTypeIPv4:
				if ip, err := netip.ParseAddr(a); err != nil || !ip.Is4() {
					msgs = []string{"must be a valid IPv4 address"}
				}
			case discoveryv1.AddressTypeFQDN:
				msgs = validation.IsDNS1123Subdomain(a)
			}
			for _, msg := range msgs {
				errs = append(errs, field.Invalid(p.Index(j), a, msg))
			}
		}
	}
	for i, port := range es.Ports {
		p := field.NewPath("ports").Index(i)
		if port.Port != nil {
			for _, msg := range validation.IsValidPortNum(int(*port.Port)) {
				errs = append(errs, field.Invalid(p.Child("port"), *port.Port, msg))
			}
		}
		if port.Protocol != nil && !serviceProtocols.Has(*port.Protocol) {
			errs = append(errs, field.NotSupported(p.Child("protocol"), *port.Protocol, sets.List(serviceProtocols)))
		}
	}
	return errs
}

func slicePorts(es *discoveryv1.EndpointSlice) string {
	if len(es.Ports) == 0 {
		return "<unset>"
	}
	var out []string
	for _, p := range es.Ports {
		if p.Port != nil {
			out = append(out, fmt.Sprint(*p.Port))
		}
	}
	return strings.Join(out, ",")
}

// sliceEndpoints is kubectl's ENDPOINTS: up to 3 addresses, then the
// number more.
func sliceEndpoints(es *discoveryv1.EndpointSlice) string {
	var all []string
	for _, ep := range es.Endpoints {
		all = append(all, ep.Addresses...)
	}
	switch {
	case len(all) == 0:
		return "<unset>"
	case len(all) > 3:
		return strings.Join(all[:3], ",") + fmt.Sprintf(" + %d more...", len(all)-3)
	}
	return strings.Join(all, ",")
}
