package apiserver

import (
	"net/netip"
	"strings"

	networkingv1 "k8s.io/api/networking/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// networking.k8s.io/v1 IPAddresses and ServiceCIDRs, stored and validated
// as Kubernetes does, with the cluster's own ServiceCIDR, "kubernetes".
// sax k allocates cluster IPs from its service CIDR itself (allocator.go)
// and doesn't yet keep an IPAddress per service, nor serve from extra
// ServiceCIDRs.
func init() {
	register(ipAddresses)
	register(serviceCIDRs)
	registerInit(func(s *Server) error {
		cidr := &networkingv1.ServiceCIDR{ObjectMeta: metav1.ObjectMeta{Name: DefaultServiceCIDRName},
			Spec: networkingv1.ServiceCIDRSpec{CIDRs: []string{s.serviceCIDR.String()}},
			Status: networkingv1.ServiceCIDRStatus{Conditions: []metav1.Condition{{Type: networkingv1.ServiceCIDRConditionReady,
				Status: metav1.ConditionTrue, Reason: "Ready", LastTransitionTime: metav1.NewTime(s.now().Truncate(1e9))}}}}
		return s.ensureObjects(s.byGV[networkingv1.SchemeGroupVersion]["servicecidrs"], cidr)
	})
}

// DefaultServiceCIDRName is the ServiceCIDR of the cluster's service
// CIDR, as Kubernetes names it.
const DefaultServiceCIDRName = "kubernetes"

func ipAddresses() *resource {
	return &resource{
		gvk:    networkingv1.SchemeGroupVersion.WithKind("IPAddress"),
		plural: "ipaddresses", singular: "ipaddress", shortNames: []string{"ip"},
		newObj:    func() runtime.Object { return &networkingv1.IPAddress{} },
		validName: canonicalIPName,
		prepare:   noPrepare,
		validate: func(obj, old runtime.Object) field.ErrorList {
			ip := obj.(*networkingv1.IPAddress)
			ref := ip.Spec.ParentRef
			rp := specPath.Child("parentRef")
			if ref == nil {
				return field.ErrorList{field.Required(rp, "")}
			}
			errs := required(ref.Resource, rp.Child("resource"))
			errs = append(errs, required(ref.Name, rp.Child("name"))...)
			if ref.Namespace != "" {
				errs = append(errs, dnsLabel(ref.Namespace, rp.Child("namespace"))...)
			}
			if o, ok := old.(*networkingv1.IPAddress); ok {
				errs = append(errs, immutable(!apiequality.Semantic.DeepEqual(o.Spec, ip.Spec), specPath, "")...)
			}
			return errs
		},
		columns: []metav1.TableColumnDefinition{{Name: "ParentRef", Type: "string", Description: "The object the address is for."}},
		cells: func(obj runtime.Object) []any {
			ref := obj.(*networkingv1.IPAddress).Spec.ParentRef
			if ref == nil {
				return []any{"<none>"}
			}
			parts := []string{ref.Resource}
			if ref.Group != "" {
				parts[0] = ref.Resource + "." + ref.Group
			}
			if ref.Namespace != "" {
				parts = append(parts, ref.Namespace)
			}
			return []any{strings.Join(append(parts, ref.Name), "/")}
		},
	}
}

// canonicalIPName checks an IPAddress's name: an IP address written as
// Go (and Kubernetes) writes it.
func canonicalIPName(name string, _ bool) []string {
	ip, err := netip.ParseAddr(name)
	switch {
	case err != nil:
		return []string{"must be a valid IP address"}
	case ip.String() != name:
		return []string{"must be in canonical form (\"" + ip.String() + "\")"}
	case ip.IsUnspecified() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsMulticast():
		return []string{"may not be unspecified, loopback, link-local or multicast"}
	}
	return nil
}

func serviceCIDRs() *resource {
	return &resource{
		gvk:    networkingv1.SchemeGroupVersion.WithKind("ServiceCIDR"),
		plural: "servicecidrs", singular: "servicecidr",
		newObj:    func() runtime.Object { return &networkingv1.ServiceCIDR{} },
		validName: apivalidation.NameIsDNSSubdomain,
		status:    true,
		prepare:   noPrepare,
		validate:  validateServiceCIDR,
		columns:   []metav1.TableColumnDefinition{{Name: "CIDRs", Type: "string", Description: "The service CIDRs."}},
		cells: func(obj runtime.Object) []any {
			return []any{strings.Join(obj.(*networkingv1.ServiceCIDR).Spec.CIDRs, ",")}
		},
	}
}

func validateServiceCIDR(obj, old runtime.Object) field.ErrorList {
	cidrs := obj.(*networkingv1.ServiceCIDR).Spec.CIDRs
	cp := specPath.Child("cidrs")
	var errs field.ErrorList
	if len(cidrs) == 0 || len(cidrs) > 2 {
		errs = append(errs, field.Invalid(cp, cidrs, "must have at least one and at most two CIDRs, one per IP family"))
	}
	families := map[bool]bool{}
	for i, c := range cidrs {
		p, err := netip.ParsePrefix(c)
		if err != nil || p.Masked() != p {
			errs = append(errs, field.Invalid(cp.Index(i), c, "must be a valid CIDR value, with no bits set past the prefix (e.g. 10.0.0.0/16)"))
			continue
		}
		if families[p.Addr().Is4()] {
			errs = append(errs, field.Invalid(cp, cidrs, "may not have two CIDRs of the same IP family"))
		}
		families[p.Addr().Is4()] = true
	}
	if o, ok := old.(*networkingv1.ServiceCIDR); ok {
		// a single-stack CIDR may gain the other family, nothing else
		was := o.Spec.CIDRs
		if !(len(was) == 1 && len(cidrs) == 2 && cidrs[0] == was[0]) && !apiequality.Semantic.DeepEqual(was, cidrs) {
			errs = append(errs, field.Invalid(cp, cidrs, "field is immutable"))
		}
	}
	return errs
}
