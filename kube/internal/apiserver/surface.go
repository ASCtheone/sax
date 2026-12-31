package apiserver

import (
	"errors"
	"fmt"
	"strings"
	"time"

	certificatesv1 "k8s.io/api/certificates/v1"
	flowcontrolv1 "k8s.io/api/flowcontrol/v1"
	resourcev1 "k8s.io/api/resource/v1"
	schedulingv1 "k8s.io/api/scheduling/v1"
	storagemigrationv1 "k8s.io/api/storagemigration/v1"
	apiresource "k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	metav1validation "k8s.io/apimachinery/pkg/apis/meta/v1/validation"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	apiregistrationv1 "k8s.io/kube-aggregator/pkg/apis/apiregistration/v1"

	"github.com/asc/sax/kube/internal/store"
)

// surfaceSchemes are the groups the rest of the built-in API surface
// (k8.2) adds, for protobuf bodies.
var surfaceSchemes = []func(*runtime.Scheme) error{
	certificatesv1.AddToScheme, flowcontrolv1.AddToScheme, resourcev1.AddToScheme, schedulingv1.AddToScheme,
	storagemigrationv1.AddToScheme, apiregistrationv1.AddToScheme,
}

// inits are what EnsureBuiltinObjects does: create the objects every
// cluster has beyond Init's namespaces and runtime classes (the system
// priority classes, the mandatory flow schemas, the local APIServices),
// added with registerInit.
var inits []func(*Server) error

// registerInit adds to what EnsureBuiltinObjects does; call it from init.
func registerInit(f func(*Server) error) { inits = append(inits, f) }

// EnsureBuiltinObjects creates the built-in objects that don't exist
// yet, after Init.
func (s *Server) EnsureBuiltinObjects() error {
	for _, f := range inits {
		if err := f(s); err != nil {
			return err
		}
	}
	return nil
}

// ensureObjects creates the objects of res that don't exist yet; an
// existing one is left as it is (an admin may have changed it).
func (s *Server) ensureObjects(res *resource, objs ...runtime.Object) error {
	for _, obj := range objs {
		m, ok := obj.(metav1.Object)
		if !ok {
			return fmt.Errorf("%s: %T has no metadata", res.plural, obj)
		}
		m.SetUID(uuid.NewUUID())
		m.SetCreationTimestamp(metav1.NewTime(s.now().Truncate(time.Second)))
		obj.GetObjectKind().SetGroupVersionKind(res.gvk)
		res.prepare(obj, nil)
		if err := validate(res, obj, nil); err != nil {
			return fmt.Errorf("%s %s: %w", res.plural, m.GetName(), err)
		}
		data, err := encodeStored(obj)
		if err != nil {
			return err
		}
		if _, err := s.st.Create(res.key(m.GetNamespace(), m.GetName()), data); err != nil && !errors.Is(err, store.ErrExists) {
			return fmt.Errorf("create %s %s: %w", res.plural, m.GetName(), err)
		}
	}
	return nil
}

// noValidation is for kinds whose content the server takes as it is.
func noValidation(runtime.Object, runtime.Object) field.ErrorList { return nil }

// noPrepare is for kinds with no defaults.
func noPrepare(runtime.Object, runtime.Object) {}

// immutable refuses a change to a field that can't change.
func immutable(changed bool, p *field.Path, value any) field.ErrorList {
	if changed {
		return field.ErrorList{field.Invalid(p, value, "field is immutable")}
	}
	return nil
}

// required refuses an empty required field.
func required(v string, p *field.Path) field.ErrorList {
	if v == "" {
		return field.ErrorList{field.Required(p, "")}
	}
	return nil
}

// dnsSubdomain checks a field that is a DNS subdomain (a driver's, a
// class's name), required.
func dnsSubdomain(v string, p *field.Path) field.ErrorList {
	if v == "" {
		return field.ErrorList{field.Required(p, "")}
	}
	var errs field.ErrorList
	for _, msg := range validation.IsDNS1123Subdomain(v) {
		errs = append(errs, field.Invalid(p, v, msg))
	}
	return errs
}

// dnsLabel checks a field that is a DNS label, required.
func dnsLabel(v string, p *field.Path) field.ErrorList {
	if v == "" {
		return field.ErrorList{field.Required(p, "")}
	}
	var errs field.ErrorList
	for _, msg := range validation.IsDNS1123Label(v) {
		errs = append(errs, field.Invalid(p, v, msg))
	}
	return errs
}

// qualifiedName checks a field that is a qualified name (a label key's
// form), required.
func qualifiedName(v string, p *field.Path) field.ErrorList {
	if v == "" {
		return field.ErrorList{field.Required(p, "")}
	}
	var errs field.ErrorList
	for _, msg := range validation.IsQualifiedName(v) {
		errs = append(errs, field.Invalid(p, v, msg))
	}
	return errs
}

// csiDriverName checks a CSI driver's name, as Kubernetes does: at most
// 63 characters, a DNS subdomain but for its case.
func csiDriverName(v string, p *field.Path) field.ErrorList {
	if v == "" {
		return field.ErrorList{field.Required(p, "")}
	}
	if len(v) > 63 {
		return field.ErrorList{field.TooLong(p, v, 63)}
	}
	var errs field.ErrorList
	for _, msg := range validation.IsDNS1123Subdomain(strings.ToLower(v)) {
		errs = append(errs, field.Invalid(p, v, msg))
	}
	return errs
}

// signerName checks a certificate signer's name: a qualified name with a
// domain prefix (example.com/my-signer).
func signerName(v string, p *field.Path) field.ErrorList {
	if v == "" {
		return field.ErrorList{field.Required(p, "")}
	}
	domain, path, ok := strings.Cut(v, "/")
	if !ok || path == "" {
		return field.ErrorList{field.Invalid(p, v, "must be a fully qualified domain and path of the form 'example.com/signer-name'")}
	}
	var errs field.ErrorList
	for _, msg := range validation.IsDNS1123Subdomain(domain) {
		errs = append(errs, field.Invalid(p, v, "the domain: "+msg))
	}
	if len(v) > 571 {
		errs = append(errs, field.TooLong(p, v, 571))
	}
	return errs
}

// nonNegativeQuantity refuses a negative quantity.
func nonNegativeQuantity(q *apiresource.Quantity, p *field.Path) field.ErrorList {
	if q != nil && q.Sign() < 0 {
		return field.ErrorList{field.Invalid(p, q.String(), "must be greater than or equal to 0")}
	}
	return nil
}

// labelSelector checks a selector, if there is one.
func labelSelector(sel *metav1.LabelSelector, p *field.Path) field.ErrorList {
	if sel == nil {
		return nil
	}
	return metav1validation.ValidateLabelSelector(sel, metav1validation.LabelSelectorValidationOptions{}, p)
}
