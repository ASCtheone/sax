package apiserver

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

var (
	servicesGV  = corev1.SchemeGroupVersion
	serviceKind = corev1.SchemeGroupVersion.WithKind("Service").GroupKind()
)

var (
	serviceTypes = sets.New(corev1.ServiceTypeClusterIP, corev1.ServiceTypeNodePort,
		corev1.ServiceTypeLoadBalancer, corev1.ServiceTypeExternalName)
	serviceProtocols = sets.New(corev1.ProtocolTCP, corev1.ProtocolUDP, corev1.ProtocolSCTP)
	affinities       = sets.New(corev1.ServiceAffinityNone, corev1.ServiceAffinityClientIP)
)

func invalid(path string, value any, msg string) field.ErrorList {
	return field.ErrorList{field.Invalid(field.NewPath(path), value, msg)}
}

func services() *resource {
	return &resource{
		gvk:    corev1.SchemeGroupVersion.WithKind("Service"),
		plural: "services", singular: "service", namespaced: true, shortNames: []string{"svc"},
		newObj:     func() runtime.Object { return &corev1.Service{} },
		validName:  apivalidation.NameIsDNS1035Label,
		status:     true,
		categories: []string{"all"},
		handlers:   map[string]handler{"proxy": serveProxy},
		prepare:    func(obj, old runtime.Object) { prepareService(obj.(*corev1.Service), oldService(old)) },
		admit: func(s *Server, obj, old runtime.Object) error {
			return s.admitService(obj.(*corev1.Service), oldService(old))
		},
		validate: func(obj, old runtime.Object) field.ErrorList {
			return validateService(obj.(*corev1.Service), oldService(old))
		},
		columns: []metav1.TableColumnDefinition{
			{Name: "Type", Type: "string", Description: "How the service is exposed."},
			{Name: "Cluster-IP", Type: "string", Description: "Its virtual IP in the cluster."},
			{Name: "External-IP", Type: "string", Description: "Its addresses outside the cluster."},
			{Name: "Port(s)", Type: "string", Description: "Its ports, with node ports."},
			{Name: "Selector", Type: "string", Description: "The pods it sends traffic to.", Priority: 1},
		},
		cells: func(obj runtime.Object) []any {
			svc := obj.(*corev1.Service)
			return []any{string(svc.Spec.Type), clusterIPCell(svc), externalIPCell(svc), portsCell(svc), selectorCell(svc.Spec.Selector)}
		},
	}
}

func oldService(old runtime.Object) *corev1.Service {
	if o, ok := old.(*corev1.Service); ok {
		return o
	}
	return nil
}

// prepareService sets a service's defaults, as Kubernetes does, and
// keeps its IPs and node ports through updates that leave them out
// (kubectl apply).
func prepareService(svc, old *corev1.Service) {
	sp := &svc.Spec
	if sp.Type == "" {
		sp.Type = corev1.ServiceTypeClusterIP
	}
	if sp.Type == corev1.ServiceTypeExternalName {
		sp.ClusterIP, sp.ClusterIPs, sp.IPFamilies, sp.IPFamilyPolicy = "", nil, nil, nil
	} else {
		single := corev1.IPFamilyPolicySingleStack
		if sp.IPFamilyPolicy == nil {
			sp.IPFamilyPolicy = &single
		}
		if len(sp.IPFamilies) == 0 {
			sp.IPFamilies = []corev1.IPFamily{corev1.IPv4Protocol}
		}
		if old != nil && sp.ClusterIP == "" && old.Spec.ClusterIP != "" {
			sp.ClusterIP = old.Spec.ClusterIP
		}
		if sp.ClusterIP == "" && len(sp.ClusterIPs) > 0 {
			sp.ClusterIP = sp.ClusterIPs[0]
		}
		if sp.ClusterIP != "" {
			sp.ClusterIPs = []string{sp.ClusterIP}
		}
		cluster := corev1.ServiceInternalTrafficPolicyCluster
		if sp.InternalTrafficPolicy == nil {
			sp.InternalTrafficPolicy = &cluster
		}
	}
	if sp.SessionAffinity == "" {
		sp.SessionAffinity = corev1.ServiceAffinityNone
	}
	if sp.SessionAffinity == corev1.ServiceAffinityClientIP && sp.SessionAffinityConfig == nil {
		timeout := int32(corev1.DefaultClientIPServiceAffinitySeconds)
		sp.SessionAffinityConfig = &corev1.SessionAffinityConfig{ClientIP: &corev1.ClientIPConfig{TimeoutSeconds: &timeout}}
	}
	if sp.SessionAffinity == corev1.ServiceAffinityNone {
		sp.SessionAffinityConfig = nil
	}
	external := sp.Type == corev1.ServiceTypeNodePort || sp.Type == corev1.ServiceTypeLoadBalancer
	if external && sp.ExternalTrafficPolicy == "" {
		sp.ExternalTrafficPolicy = corev1.ServiceExternalTrafficPolicyCluster
	}
	if !external {
		sp.ExternalTrafficPolicy = ""
	}
	for i := range sp.Ports {
		p := &sp.Ports[i]
		if p.Protocol == "" {
			p.Protocol = corev1.ProtocolTCP
		}
		if p.TargetPort == (intstr.IntOrString{}) {
			p.TargetPort = intstr.FromInt32(p.Port)
		}
		switch {
		case !external:
			p.NodePort = 0
		case p.NodePort == 0 && old != nil:
			for _, op := range old.Spec.Ports {
				if op.Port == p.Port && op.Protocol == p.Protocol {
					p.NodePort = op.NodePort
				}
			}
		}
	}
}

// admitService gives the service its cluster IP and node ports, and
// frees those it no longer has.
func (s *Server) admitService(svc, old *corev1.Service) error {
	c := claim{Namespace: svc.Namespace, Name: svc.Name, UID: svc.UID}
	if old != nil {
		c.UID = old.UID
	}
	if errs := validateService(svc, old); len(errs) > 0 {
		return nil // validate reports them
	}
	sp := &svc.Spec
	if sp.Type != corev1.ServiceTypeExternalName && sp.ClusterIP != corev1.ClusterIPNone &&
		(old == nil || sp.ClusterIP != old.Spec.ClusterIP || sp.ClusterIP == "") {
		ip, err := s.claimIP(sp.ClusterIP, c)
		if err != nil {
			return err
		}
		sp.ClusterIP, sp.ClusterIPs = ip, []string{ip}
	}
	used := map[int32]bool{}
	for i := range sp.Ports {
		p := &sp.Ports[i]
		if sp.Type != corev1.ServiceTypeNodePort && sp.Type != corev1.ServiceTypeLoadBalancer {
			continue
		}
		port, err := s.claimNodePort(p.NodePort, fmt.Sprintf("spec.ports[%d].nodePort", i), c)
		if err != nil {
			return err
		}
		p.NodePort, used[port] = port, true
	}
	if old != nil {
		for _, op := range old.Spec.Ports {
			if op.NodePort != 0 && !used[op.NodePort] {
				s.release("nodeports", strconv.Itoa(int(op.NodePort)), c)
			}
		}
		if old.Spec.ClusterIP != "" && old.Spec.ClusterIP != corev1.ClusterIPNone && old.Spec.ClusterIP != sp.ClusterIP {
			s.release("serviceips", old.Spec.ClusterIP, c)
		}
	}
	return nil
}

func validateService(svc, old *corev1.Service) field.ErrorList {
	spec := field.NewPath("spec")
	sp := svc.Spec
	var errs field.ErrorList
	if !serviceTypes.Has(sp.Type) {
		errs = append(errs, field.NotSupported(spec.Child("type"), sp.Type, sets.List(serviceTypes)))
	}
	if sp.Type == corev1.ServiceTypeExternalName {
		for _, msg := range validation.IsDNS1123Subdomain(sp.ExternalName) {
			errs = append(errs, field.Invalid(spec.Child("externalName"), sp.ExternalName, msg))
		}
	} else if len(sp.Ports) == 0 && sp.ClusterIP != corev1.ClusterIPNone {
		errs = append(errs, field.Required(spec.Child("ports"), ""))
	}
	if !affinities.Has(sp.SessionAffinity) {
		errs = append(errs, field.NotSupported(spec.Child("sessionAffinity"), sp.SessionAffinity, sets.List(affinities)))
	}
	names := sets.New[string]()
	for i, p := range sp.Ports {
		pp := spec.Child("ports").Index(i)
		if len(sp.Ports) > 1 && p.Name == "" {
			errs = append(errs, field.Required(pp.Child("name"), "a name is required when there is more than one port"))
		}
		if p.Name != "" {
			if names.Has(p.Name) {
				errs = append(errs, field.Duplicate(pp.Child("name"), p.Name))
			}
			names.Insert(p.Name)
			for _, msg := range validation.IsDNS1123Label(p.Name) {
				errs = append(errs, field.Invalid(pp.Child("name"), p.Name, msg))
			}
		}
		for _, msg := range validation.IsValidPortNum(int(p.Port)) {
			errs = append(errs, field.Invalid(pp.Child("port"), p.Port, msg))
		}
		if !serviceProtocols.Has(p.Protocol) {
			errs = append(errs, field.NotSupported(pp.Child("protocol"), p.Protocol, sets.List(serviceProtocols)))
		}
		if p.TargetPort.Type == intstr.Int {
			for _, msg := range validation.IsValidPortNum(p.TargetPort.IntValue()) {
				errs = append(errs, field.Invalid(pp.Child("targetPort"), p.TargetPort.IntValue(), msg))
			}
		} else {
			for _, msg := range validation.IsValidPortName(p.TargetPort.StrVal) {
				errs = append(errs, field.Invalid(pp.Child("targetPort"), p.TargetPort.StrVal, msg))
			}
		}
	}
	for k, v := range sp.Selector {
		for _, msg := range validation.IsQualifiedName(k) {
			errs = append(errs, field.Invalid(spec.Child("selector").Key(k), k, msg))
		}
		for _, msg := range validation.IsValidLabelValue(v) {
			errs = append(errs, field.Invalid(spec.Child("selector").Key(k), v, msg))
		}
	}
	if old != nil && old.Spec.ClusterIP != "" && sp.ClusterIP != old.Spec.ClusterIP &&
		old.Spec.Type != corev1.ServiceTypeExternalName && sp.Type != corev1.ServiceTypeExternalName {
		errs = append(errs, field.Invalid(spec.Child("clusterIP"), sp.ClusterIP, "field is immutable"))
	}
	return errs
}

func clusterIPCell(svc *corev1.Service) string {
	if svc.Spec.Type == corev1.ServiceTypeExternalName {
		return "<none>"
	}
	return svc.Spec.ClusterIP
}

func externalIPCell(svc *corev1.Service) string {
	switch {
	case svc.Spec.Type == corev1.ServiceTypeExternalName:
		return svc.Spec.ExternalName
	case len(svc.Spec.ExternalIPs) > 0:
		return strings.Join(svc.Spec.ExternalIPs, ",")
	case svc.Spec.Type == corev1.ServiceTypeLoadBalancer:
		return "<pending>"
	}
	return "<none>"
}

// portsCell is kubectl's PORT(S): 80/TCP, or 80:30080/TCP.
func portsCell(svc *corev1.Service) string {
	if len(svc.Spec.Ports) == 0 {
		return "<none>"
	}
	var out []string
	for _, p := range svc.Spec.Ports {
		if p.NodePort != 0 {
			out = append(out, fmt.Sprintf("%d:%d/%s", p.Port, p.NodePort, p.Protocol))
		} else {
			out = append(out, fmt.Sprintf("%d/%s", p.Port, p.Protocol))
		}
	}
	return strings.Join(out, ",")
}

func selectorCell(sel map[string]string) string {
	if len(sel) == 0 {
		return "<none>"
	}
	var out []string
	for k, v := range sel {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}
