package apiserver

import (
	"net/netip"
	"slices"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	metav1validation "k8s.io/apimachinery/pkg/apis/meta/v1/validation"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

func init() { register(networkPolicies) }

// networkPolicies say which traffic reaches and leaves pods; every
// node's agent enforces them (kube/internal/proxy's PolicyRules).
func networkPolicies() *resource {
	return &resource{
		gvk:    networkingv1.SchemeGroupVersion.WithKind("NetworkPolicy"),
		plural: "networkpolicies", singular: "networkpolicy", namespaced: true, shortNames: []string{"netpol"},
		newObj:    func() runtime.Object { return &networkingv1.NetworkPolicy{} },
		validName: apivalidation.NameIsDNSSubdomain,
		hasSpec:   true,
		prepare:   func(obj, _ runtime.Object) { defaultNetworkPolicy(&obj.(*networkingv1.NetworkPolicy).Spec) },
		validate: func(obj, _ runtime.Object) field.ErrorList {
			return validateNetworkPolicy(&obj.(*networkingv1.NetworkPolicy).Spec, field.NewPath("spec"))
		},
		columns: []metav1.TableColumnDefinition{{Name: "Pod-Selector", Type: "string", Description: "The pods it applies to."}},
		cells: func(obj runtime.Object) []any {
			return []any{metav1.FormatLabelSelector(&obj.(*networkingv1.NetworkPolicy).Spec.PodSelector)}
		},
	}
}

// defaultNetworkPolicy sets Kubernetes' defaults: ports are TCP, and
// without policyTypes a policy is for Ingress, and Egress if it has
// egress rules.
func defaultNetworkPolicy(spec *networkingv1.NetworkPolicySpec) {
	for i := range spec.Ingress {
		defaultProtocols(spec.Ingress[i].Ports)
	}
	for i := range spec.Egress {
		defaultProtocols(spec.Egress[i].Ports)
	}
	if len(spec.PolicyTypes) == 0 {
		spec.PolicyTypes = []networkingv1.PolicyType{networkingv1.PolicyTypeIngress}
		if len(spec.Egress) > 0 {
			spec.PolicyTypes = append(spec.PolicyTypes, networkingv1.PolicyTypeEgress)
		}
	}
}

func defaultProtocols(ports []networkingv1.NetworkPolicyPort) {
	for i := range ports {
		if ports[i].Protocol == nil {
			tcp := corev1.ProtocolTCP
			ports[i].Protocol = &tcp
		}
	}
}

var selectorOpts = metav1validation.LabelSelectorValidationOptions{}

// validateNetworkPolicy checks a spec as Kubernetes' validation does.
func validateNetworkPolicy(spec *networkingv1.NetworkPolicySpec, path *field.Path) field.ErrorList {
	errs := metav1validation.ValidateLabelSelector(&spec.PodSelector, selectorOpts, path.Child("podSelector"))
	for i, r := range spec.Ingress {
		p := path.Child("ingress").Index(i)
		errs = append(errs, validatePolicyPorts(r.Ports, p.Child("ports"))...)
		errs = append(errs, validatePolicyPeers(r.From, p.Child("from"))...)
	}
	for i, r := range spec.Egress {
		p := path.Child("egress").Index(i)
		errs = append(errs, validatePolicyPorts(r.Ports, p.Child("ports"))...)
		errs = append(errs, validatePolicyPeers(r.To, p.Child("to"))...)
	}
	types := path.Child("policyTypes")
	allowed := []string{string(networkingv1.PolicyTypeIngress), string(networkingv1.PolicyTypeEgress)}
	for i, t := range spec.PolicyTypes {
		if !slices.Contains(allowed, string(t)) {
			errs = append(errs, field.NotSupported(types.Index(i), t, allowed))
		}
	}
	if len(spec.PolicyTypes) > len(allowed) {
		errs = append(errs, field.Invalid(types, spec.PolicyTypes, "may not specify more than two policyTypes"))
	}
	return errs
}

func validatePolicyPorts(ports []networkingv1.NetworkPolicyPort, path *field.Path) field.ErrorList {
	var errs field.ErrorList
	for i, p := range ports {
		errs = append(errs, validatePolicyPort(p, path.Index(i))...)
	}
	return errs
}

func validatePolicyPort(p networkingv1.NetworkPolicyPort, path *field.Path) field.ErrorList {
	var errs field.ErrorList
	protocols := []string{string(corev1.ProtocolTCP), string(corev1.ProtocolUDP), string(corev1.ProtocolSCTP)}
	if p.Protocol != nil && !slices.Contains(protocols, string(*p.Protocol)) {
		errs = append(errs, field.NotSupported(path.Child("protocol"), *p.Protocol, protocols))
	}
	end := path.Child("endPort")
	switch {
	case p.Port == nil:
		if p.EndPort != nil {
			errs = append(errs, field.Invalid(end, *p.EndPort, "may not be specified when `port` is not specified"))
		}
	case p.Port.Type == intstr.Int:
		for _, msg := range validation.IsValidPortNum(int(p.Port.IntVal)) {
			errs = append(errs, field.Invalid(path.Child("port"), p.Port.IntVal, msg))
		}
		if p.EndPort != nil {
			if *p.EndPort < p.Port.IntVal {
				errs = append(errs, field.Invalid(end, *p.EndPort, "must be greater than or equal to `port`"))
			}
			for _, msg := range validation.IsValidPortNum(int(*p.EndPort)) {
				errs = append(errs, field.Invalid(end, *p.EndPort, msg))
			}
		}
	default:
		if p.EndPort != nil {
			errs = append(errs, field.Invalid(end, *p.EndPort, "may not be specified when `port` is non-numeric"))
		}
		for _, msg := range validation.IsValidPortName(p.Port.StrVal) {
			errs = append(errs, field.Invalid(path.Child("port"), p.Port.StrVal, msg))
		}
	}
	return errs
}

func validatePolicyPeers(peers []networkingv1.NetworkPolicyPeer, path *field.Path) field.ErrorList {
	var errs field.ErrorList
	for i, p := range peers {
		errs = append(errs, validatePolicyPeer(p, path.Index(i))...)
	}
	return errs
}

// validatePolicyPeer: a pod selector, a namespace selector or both; or
// else an ipBlock.
func validatePolicyPeer(p networkingv1.NetworkPolicyPeer, path *field.Path) field.ErrorList {
	var errs field.ErrorList
	n := 0
	if p.PodSelector != nil {
		n++
		errs = append(errs, metav1validation.ValidateLabelSelector(p.PodSelector, selectorOpts, path.Child("podSelector"))...)
	}
	if p.NamespaceSelector != nil {
		n++
		errs = append(errs, metav1validation.ValidateLabelSelector(p.NamespaceSelector, selectorOpts, path.Child("namespaceSelector"))...)
	}
	if p.IPBlock != nil {
		n++
		errs = append(errs, validateIPBlock(p.IPBlock, path.Child("ipBlock"))...)
	}
	switch {
	case n == 0:
		errs = append(errs, field.Required(path, "must specify a peer"))
	case n > 1 && p.IPBlock != nil:
		errs = append(errs, field.Forbidden(path, "may not specify both ipBlock and another peer"))
	}
	return errs
}

// validateIPBlock: a CIDR, and exceptions strictly inside it.
func validateIPBlock(b *networkingv1.IPBlock, path *field.Path) field.ErrorList {
	if b.CIDR == "" {
		return field.ErrorList{field.Required(path.Child("cidr"), "")}
	}
	cidr, err := netip.ParsePrefix(b.CIDR)
	if err != nil {
		return field.ErrorList{field.Invalid(path.Child("cidr"), b.CIDR, "must be a valid CIDR")}
	}
	var errs field.ErrorList
	for i, e := range b.Except {
		p := path.Child("except").Index(i)
		ex, err := netip.ParsePrefix(e)
		switch {
		case err != nil:
			errs = append(errs, field.Invalid(p, e, "must be a valid CIDR"))
		case ex.Addr().Is4() != cidr.Addr().Is4() || ex.Bits() <= cidr.Bits() || !cidr.Contains(ex.Addr()):
			errs = append(errs, field.Invalid(p, e, "must be a strict subset of `cidr`"))
		}
	}
	return errs
}
