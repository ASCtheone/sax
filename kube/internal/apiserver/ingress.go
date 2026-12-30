package apiserver

import (
	"errors"
	"fmt"
	"strings"

	networkingv1 "k8s.io/api/networking/v1"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"

	"github.com/asc/sax/kube/internal/store"
)

// The built-in IngressClass, served by every node's agent.
const (
	IngressClass      = "sax"
	IngressController = "k.sax.dev/ingress"
	// DefaultIngressClassAnnotation marks the class ingresses without
	// one get.
	DefaultIngressClassAnnotation = "ingressclass.kubernetes.io/is-default-class"
)

var pathTypes = []networkingv1.PathType{networkingv1.PathTypeExact, networkingv1.PathTypePrefix, networkingv1.PathTypeImplementationSpecific}

func ingressClasses() *resource {
	return &resource{
		gvk:    networkingv1.SchemeGroupVersion.WithKind("IngressClass"),
		plural: "ingressclasses", singular: "ingressclass",
		newObj:    func() runtime.Object { return &networkingv1.IngressClass{} },
		validName: apivalidation.NameIsDNSSubdomain, hasSpec: true,
		prepare: func(runtime.Object, runtime.Object) {},
		validate: func(obj, old runtime.Object) field.ErrorList {
			ic := obj.(*networkingv1.IngressClass)
			var errs field.ErrorList
			if ic.Spec.Controller == "" {
				errs = append(errs, field.Required(field.NewPath("spec", "controller"), ""))
			} else if msgs := validation.IsDomainPrefixedPath(field.NewPath("spec", "controller"), ic.Spec.Controller); len(msgs) > 0 {
				errs = append(errs, msgs...)
			}
			if o, ok := old.(*networkingv1.IngressClass); ok && o.Spec.Controller != ic.Spec.Controller {
				errs = append(errs, field.Invalid(field.NewPath("spec", "controller"), ic.Spec.Controller, "field is immutable"))
			}
			return errs
		},
		columns: []metav1.TableColumnDefinition{
			{Name: "Controller", Type: "string", Description: "What serves its ingresses."},
			{Name: "Parameters", Type: "string", Description: "Its controller's parameters."},
		},
		cells: func(obj runtime.Object) []any {
			ic := obj.(*networkingv1.IngressClass)
			params := "<none>"
			if p := ic.Spec.Parameters; p != nil {
				params = p.Kind + "/" + p.Name
			}
			return []any{ic.Spec.Controller, params}
		},
	}
}

// EnsureIngressClass creates the built-in sax class, the default, unless
// it is there.
func (s *Server) EnsureIngressClass() error {
	res := s.byGV[networkingv1.SchemeGroupVersion]["ingressclasses"]
	ic := &networkingv1.IngressClass{
		ObjectMeta: metav1.ObjectMeta{Name: IngressClass, UID: uuid.NewUUID(), CreationTimestamp: metav1.NewTime(s.now().Truncate(1e9)),
			Annotations: map[string]string{DefaultIngressClassAnnotation: "true"}},
		Spec: networkingv1.IngressClassSpec{Controller: IngressController},
	}
	ic.GetObjectKind().SetGroupVersionKind(res.gvk)
	data, err := encodeStored(ic)
	if err != nil {
		return err
	}
	if _, err := s.st.Create(res.key("", ic.Name), data); err != nil && !errors.Is(err, store.ErrExists) {
		return fmt.Errorf("create ingress class %s: %w", ic.Name, err)
	}
	return nil
}

func ingresses() *resource {
	return &resource{
		gvk:    networkingv1.SchemeGroupVersion.WithKind("Ingress"),
		plural: "ingresses", singular: "ingress", namespaced: true, shortNames: []string{"ing"},
		newObj:    func() runtime.Object { return &networkingv1.Ingress{} },
		validName: apivalidation.NameIsDNSSubdomain,
		status:    true, hasSpec: true,
		prepare: func(obj, _ runtime.Object) {
			ing := obj.(*networkingv1.Ingress)
			for i := range ing.Spec.Rules {
				if h := ing.Spec.Rules[i].HTTP; h != nil {
					for j := range h.Paths {
						if h.Paths[j].PathType == nil {
							t := networkingv1.PathTypeImplementationSpecific
							h.Paths[j].PathType = &t
						}
					}
				}
			}
		},
		admit: func(s *Server, obj, old runtime.Object) error {
			ing := obj.(*networkingv1.Ingress)
			if old == nil && ing.Spec.IngressClassName == nil && ing.Annotations["kubernetes.io/ingress.class"] == "" {
				return s.defaultIngressClass(ing)
			}
			return nil
		},
		validate: func(obj, _ runtime.Object) field.ErrorList {
			return validateIngress(&obj.(*networkingv1.Ingress).Spec, field.NewPath("spec"))
		},
		columns: []metav1.TableColumnDefinition{
			{Name: "Class", Type: "string", Description: "Its ingress class."},
			{Name: "Hosts", Type: "string", Description: "The hosts it routes."},
			{Name: "Address", Type: "string", Description: "Where it is served."},
			{Name: "Ports", Type: "string", Description: "Its ports."},
		},
		cells: func(obj runtime.Object) []any { return ingressCells(obj.(*networkingv1.Ingress)) },
	}
}

func ingressCells(ing *networkingv1.Ingress) []any {
	class := "<none>"
	if ing.Spec.IngressClassName != nil {
		class = *ing.Spec.IngressClassName
	}
	var hosts, addrs []string
	for _, r := range ing.Spec.Rules {
		if r.Host == "" {
			hosts = append(hosts, "*")
		} else {
			hosts = append(hosts, r.Host)
		}
	}
	if len(hosts) == 0 {
		hosts = []string{"*"}
	}
	for _, lb := range ing.Status.LoadBalancer.Ingress {
		if lb.IP != "" {
			addrs = append(addrs, lb.IP)
		} else {
			addrs = append(addrs, lb.Hostname)
		}
	}
	ports := "80"
	if len(ing.Spec.TLS) > 0 {
		ports = "80, 443"
	}
	return []any{class, strings.Join(hosts, ","), strings.Join(addrs, ","), ports}
}

func validateIngress(s *networkingv1.IngressSpec, spec *field.Path) field.ErrorList {
	var errs field.ErrorList
	if s.DefaultBackend == nil && len(s.Rules) == 0 {
		errs = append(errs, field.Invalid(spec, "", "either `defaultBackend` or `rules` must be specified"))
	}
	if s.DefaultBackend != nil {
		errs = append(errs, validateBackend(s.DefaultBackend, spec.Child("defaultBackend"))...)
	}
	for i, r := range s.Rules {
		rp := spec.Child("rules").Index(i)
		if r.Host != "" {
			errs = append(errs, validateIngressHost(r.Host, rp.Child("host"))...)
		}
		if r.HTTP == nil {
			continue
		}
		if len(r.HTTP.Paths) == 0 {
			errs = append(errs, field.Required(rp.Child("http", "paths"), ""))
		}
		for j, p := range r.HTTP.Paths {
			pp := rp.Child("http", "paths").Index(j)
			switch {
			case !isOneOf(*p.PathType, pathTypes):
				errs = append(errs, field.NotSupported(pp.Child("pathType"), *p.PathType, pathTypes))
			case !strings.HasPrefix(p.Path, "/"):
				errs = append(errs, field.Invalid(pp.Child("path"), p.Path, "must be an absolute path"))
			case *p.PathType != networkingv1.PathTypeImplementationSpecific && strings.ContainsAny(p.Path, "*?#"):
				errs = append(errs, field.Invalid(pp.Child("path"), p.Path, "must not contain *, ? or #"))
			}
			errs = append(errs, validateBackend(&p.Backend, pp.Child("backend"))...)
		}
	}
	for i, t := range s.TLS {
		for j, h := range t.Hosts {
			errs = append(errs, validateIngressHost(h, spec.Child("tls").Index(i).Child("hosts").Index(j))...)
		}
		if t.SecretName != "" {
			for _, msg := range apivalidation.NameIsDNSSubdomain(t.SecretName, false) {
				errs = append(errs, field.Invalid(spec.Child("tls").Index(i).Child("secretName"), t.SecretName, msg))
			}
		}
	}
	return errs
}

func isOneOf[T comparable](v T, set []T) bool {
	for _, s := range set {
		if s == v {
			return true
		}
	}
	return false
}

func validateIngressHost(h string, path *field.Path) field.ErrorList {
	var msgs []string
	if strings.HasPrefix(h, "*.") {
		msgs = validation.IsWildcardDNS1123Subdomain(h)
	} else {
		msgs = validation.IsDNS1123Subdomain(h)
	}
	var errs field.ErrorList
	for _, msg := range msgs {
		errs = append(errs, field.Invalid(path, h, msg))
	}
	return errs
}

func validateBackend(b *networkingv1.IngressBackend, path *field.Path) field.ErrorList {
	switch {
	case b.Resource != nil:
		return field.ErrorList{field.Forbidden(path.Child("resource"), "resource backends are not supported yet")}
	case b.Service == nil:
		return field.ErrorList{field.Required(path.Child("service"), "")}
	}
	var errs field.ErrorList
	for _, msg := range validation.IsDNS1035Label(b.Service.Name) {
		errs = append(errs, field.Invalid(path.Child("service", "name"), b.Service.Name, msg))
	}
	switch p := b.Service.Port; {
	case p.Name != "" && p.Number != 0:
		errs = append(errs, field.Invalid(path.Child("service", "port"), p, "cannot set both port name & port number"))
	case p.Name != "":
		for _, msg := range validation.IsValidPortName(p.Name) {
			errs = append(errs, field.Invalid(path.Child("service", "port", "name"), p.Name, msg))
		}
	default:
		for _, msg := range validation.IsValidPortNum(int(p.Number)) {
			errs = append(errs, field.Invalid(path.Child("service", "port", "number"), p.Number, msg))
		}
	}
	return errs
}

// defaultIngressClass gives an ingress without a class the default one,
// as Kubernetes' DefaultIngressClass admission does.
func (s *Server) defaultIngressClass(ing *networkingv1.Ingress) error {
	res := s.byGV[networkingv1.SchemeGroupVersion]["ingressclasses"]
	page, err := s.st.List(res.prefix(""), store.ListOptions{})
	if err != nil {
		return err
	}
	var newest *networkingv1.IngressClass
	for _, kv := range page.Items {
		obj, err := res.decodeStored(kv)
		if err != nil {
			return err
		}
		ic := obj.(*networkingv1.IngressClass)
		if ic.Annotations[DefaultIngressClassAnnotation] == "true" && (newest == nil || ic.CreationTimestamp.After(newest.CreationTimestamp.Time)) {
			newest = ic
		}
	}
	if newest != nil {
		name := newest.Name
		ing.Spec.IngressClassName = &name
	}
	return nil
}
