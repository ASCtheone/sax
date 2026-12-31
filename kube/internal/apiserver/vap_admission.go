package apiserver

import (
	"context"
	"errors"
	"fmt"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/admission"
	"k8s.io/apiserver/pkg/admission/plugin/policy/matching"
	authnuser "k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/warning"
)

// EnableAdmissionPolicies turns Mutating- and ValidatingAdmissionPolicies
// on (before the server serves): every write is changed and checked by
// the policies bound to it, which the server follows from the store
// until ctx ends.
func (s *Server) EnableAdmissionPolicies(ctx context.Context, logf func(string, ...any)) error {
	cache := newPolicyCache(s, logf)
	rev, err := cache.list()
	if err != nil {
		return err
	}
	go cache.follow(ctx, rev)
	mcache := newMutatingPolicyCache(s, logf)
	if rev, err = mcache.list(); err != nil {
		return err
	}
	go mcache.follow(ctx, rev)
	// mutating policies mutate before the validating ones validate
	s.AddAdmitter(newMutatingPolicyAdmission(s, mcache, logf))
	s.AddAdmitter(newPolicyAdmission(s, cache, logf))
	return nil
}

// policyAdmission is an Admitter that evaluates the policies as
// Kubernetes' ValidatingAdmissionPolicy plugin does.
type policyAdmission struct {
	s       *Server
	cache   *policyCache
	matcher *matching.Matcher
	logf    func(string, ...any)
}

func newPolicyAdmission(s *Server, cache *policyCache, logf func(string, ...any)) *policyAdmission {
	lister := namespaceLister{s: s}
	return &policyAdmission{s: s, cache: cache, logf: logf,
		matcher: matching.NewMatcher(lister, namespaceClient(lister.Get))}
}

func (*policyAdmission) Mutate(context.Context, AdmissionRequest) (runtime.Object, error) {
	return nil, nil
}

// denial is a policy's refusal, for the error.
type denial struct {
	policy, binding string // binding "": the policy itself failed
	message         string
	reason          metav1.StatusReason
}

// Validate refuses a write any Deny binding's policy fails, warns for
// Warn bindings and logs for Audit ones.
func (pa *policyAdmission) Validate(ctx context.Context, req AdmissionRequest) error {
	bound := pa.cache.snapshot()
	if len(bound) == 0 {
		return nil
	}
	attrs := admissionAttributes(req)
	var denied []denial
	for _, bp := range bound {
		denied = append(denied, pa.check(ctx, attrs, bp)...)
	}
	if len(denied) == 0 {
		return nil
	}
	return denialError(attrs, denied[0])
}

// check evaluates one policy under each of its bindings.
func (pa *policyAdmission) check(ctx context.Context, attrs admission.Attributes, bp boundPolicy) []denial {
	p := bp.policy.policy
	configErr := func(binding string, err error) []denial {
		if failurePolicy(p) == admissionregistrationv1.Ignore {
			return nil
		}
		what := "policy"
		if binding != "" {
			what = "binding"
		}
		return []denial{{policy: p.Name, binding: binding, message: fmt.Sprintf("failed to configure %s: %v", what, err)}}
	}
	ok, gvr, gvk, err := pa.matcher.Matches(attrs, objectInterfaces{}, criteria{p.Spec.MatchConstraints})
	switch {
	case err != nil:
		return configErr("", err)
	case !ok:
		return nil
	case bp.policy.err != nil:
		return configErr("", bp.policy.err)
	}
	var denied []denial
	for _, b := range bp.bindings {
		if m := b.Spec.MatchResources; m != nil {
			ok, _, _, err := pa.matcher.Matches(attrs, objectInterfaces{}, criteria{m})
			if err != nil {
				denied = append(denied, configErr(b.Name, err)...)
			}
			if err != nil || !ok {
				continue
			}
		}
		denied = append(denied, pa.checkBinding(ctx, attrs, bp.policy, b, gvr, gvk, configErr)...)
	}
	return denied
}

// checkBinding evaluates a policy with each of a binding's params, and
// acts on the failures as the binding says.
func (pa *policyAdmission) checkBinding(ctx context.Context, attrs admission.Attributes, cp *compiledPolicy,
	b *admissionregistrationv1.ValidatingAdmissionPolicyBinding, gvr schema.GroupVersionResource, gvk schema.GroupVersionKind,
	configErr func(string, error) []denial) []denial {
	params, err := pa.params(cp.policy, b, attrs.GetNamespace())
	if err != nil {
		return configErr(b.Name, err)
	}
	ns, err := pa.namespaceOf(ctx, attrs)
	if err != nil {
		return configErr(b.Name, err)
	}
	// gvk is the request's own kind (no kind has equivalents), so
	// nothing is converted
	va, err := admission.NewVersionedAttributes(attrs, gvk, objectInterfaces{})
	if err != nil {
		return configErr(b.Name, fmt.Errorf("failed to convert object version: %w", err))
	}
	var denied []denial
	for _, param := range params {
		for _, d := range evaluatePolicy(ctx, cp, va, gvr, param, ns, policyAuthorizer{s: pa.s}) {
			denied = append(denied, pa.act(ctx, cp.policy.Name, b, d)...)
		}
	}
	return denied
}

// act applies a binding's validation actions to a failure.
func (pa *policyAdmission) act(ctx context.Context, policy string, b *admissionregistrationv1.ValidatingAdmissionPolicyBinding, d decision) []denial {
	var denied []denial
	for _, a := range b.Spec.ValidationActions {
		switch a {
		case admissionregistrationv1.Deny:
			denied = append(denied, denial{policy: policy, binding: b.Name, message: d.message, reason: d.reason})
		case admissionregistrationv1.Warn:
			warning.AddWarning(ctx, "", fmt.Sprintf("Validation failed for ValidatingAdmissionPolicy '%s' with binding '%s': %s", policy, b.Name, d.message))
		case admissionregistrationv1.Audit:
			pa.logf("admission policy %s, binding %s: audit: %s", policy, b.Name, d.message)
		}
	}
	return denied
}

// namespaceOf is the request's namespace object (nil for a cluster-wide
// object, and for a namespace itself, as in Kubernetes).
func (pa *policyAdmission) namespaceOf(ctx context.Context, attrs admission.Attributes) (*corev1.Namespace, error) {
	if attrs.GetNamespace() == "" || attrs.GetKind() == corev1.SchemeGroupVersion.WithKind("Namespace") {
		return nil, nil
	}
	return pa.matcher.GetNamespace(ctx, attrs.GetNamespace())
}

func failurePolicy(p *admissionregistrationv1.ValidatingAdmissionPolicy) admissionregistrationv1.FailurePolicyType {
	if p.Spec.FailurePolicy == nil {
		return admissionregistrationv1.Fail
	}
	return *p.Spec.FailurePolicy
}

// denialError is Kubernetes' error for a refusal: Forbidden, with the
// validation's reason and its code.
func denialError(attrs admission.Attributes, d denial) error {
	msg := fmt.Sprintf("ValidatingAdmissionPolicy '%s' denied request: %s", d.policy, d.message)
	if d.binding != "" {
		msg = fmt.Sprintf("ValidatingAdmissionPolicy '%s' with binding '%s' denied request: %s", d.policy, d.binding, d.message)
	}
	var err *apierrors.StatusError
	if !errors.As(admission.NewForbidden(attrs, errors.New(msg)), &err) {
		return apierrors.NewForbidden(schema.GroupResource{}, attrs.GetName(), errors.New(msg))
	}
	reason := d.reason
	if reason == "" {
		reason = metav1.StatusReasonInvalid
	}
	err.ErrStatus.Reason, err.ErrStatus.Code = reason, reasonCode(reason)
	if err.ErrStatus.Details != nil {
		err.ErrStatus.Details.Causes = append(err.ErrStatus.Details.Causes, metav1.StatusCause{Message: msg})
	}
	return err
}

func reasonCode(r metav1.StatusReason) int32 {
	switch r {
	case metav1.StatusReasonForbidden:
		return 403
	case metav1.StatusReasonUnauthorized:
		return 401
	case metav1.StatusReasonRequestEntityTooLarge:
		return 413
	}
	return 422
}

// admissionAttributes is a write as k8s.io/apiserver's admission sees it.
func admissionAttributes(req AdmissionRequest) admission.Attributes {
	u := &authnuser.DefaultInfo{Name: req.User.Name, UID: req.User.UID, Groups: req.User.Groups, Extra: req.User.Extra}
	return admission.NewAttributesRecord(withKind(req.Object, req.Kind), withKind(req.OldObject, req.Kind), req.Kind,
		req.Namespace, req.Name, req.Resource, req.Subresource, admission.Operation(req.Operation), nil, req.DryRun, u)
}

// withKind is obj with its apiVersion and kind those of the request (CEL
// shows them); nil stays nil.
func withKind(obj runtime.Object, gvk schema.GroupVersionKind) runtime.Object {
	if obj == nil || obj.GetObjectKind().GroupVersionKind() == gvk {
		return obj
	}
	out := obj.DeepCopyObject()
	out.GetObjectKind().SetGroupVersionKind(gvk)
	return out
}

// criteria is match resources, as the matcher takes them.
type criteria struct {
	m *admissionregistrationv1.MatchResources
}

func (c criteria) GetParsedNamespaceSelector() (labels.Selector, error) {
	return metav1.LabelSelectorAsSelector(c.m.NamespaceSelector)
}

func (c criteria) GetParsedObjectSelector() (labels.Selector, error) {
	return metav1.LabelSelectorAsSelector(c.m.ObjectSelector)
}

func (c criteria) GetMatchResources() admissionregistrationv1.MatchResources { return *c.m }

// objectInterfaces is what the matcher needs for matchPolicy Equivalent:
// no kind has equivalents yet, so Equivalent matches as Exact does.
type objectInterfaces struct{}

var noEquivalents = runtime.NewEquivalentResourceRegistry()

func (objectInterfaces) GetObjectCreater() runtime.ObjectCreater     { return nil }
func (objectInterfaces) GetObjectTyper() runtime.ObjectTyper         { return nil }
func (objectInterfaces) GetObjectDefaulter() runtime.ObjectDefaulter { return nil }
func (objectInterfaces) GetObjectConvertor() runtime.ObjectConvertor { return nil }
func (objectInterfaces) GetEquivalentResourceMapper() runtime.EquivalentResourceMapper {
	return noEquivalents
}
