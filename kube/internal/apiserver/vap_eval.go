package apiserver

import (
	"context"
	"errors"
	"fmt"
	"strings"

	celtypes "github.com/google/cel-go/common/types"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/admission"
	plugincel "k8s.io/apiserver/pkg/admission/plugin/cel"
	celconfig "k8s.io/apiserver/pkg/apis/cel"
	"k8s.io/apiserver/pkg/authorization/authorizer"
	"k8s.io/client-go/kubernetes"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
	corelisters "k8s.io/client-go/listers/core/v1"

	"github.com/asc/sax/kube/internal/store"
)

// decision is a failed validation: its message and reason.
type decision struct {
	message string
	reason  metav1.StatusReason
}

// evaluatePolicy evaluates a policy's validations with one param, as
// Kubernetes' validator does: errors follow the failure policy, and a
// failure's message is its messageExpression's, its message, or its
// expression.
func evaluatePolicy(ctx context.Context, cp *compiledPolicy, va *admission.VersionedAttributes, gvr schema.GroupVersionResource,
	param runtime.Object, ns *corev1.Namespace, authz authorizer.UnconditionalAuthorizer) []decision {
	fail := failurePolicy(cp.policy) == admissionregistrationv1.Fail
	onError := func(err error) []decision {
		if !fail {
			return nil
		}
		return []decision{{message: err.Error()}}
	}
	if cp.matcher != nil {
		m := cp.matcher.Match(ctx, va, param, authz)
		if m.Error != nil {
			return onError(m.Error)
		}
		if !m.Matches {
			return nil
		}
	}
	req := plugincel.CreateAdmissionRequest(va.Attributes, metav1.GroupVersionResource(gvr), metav1.GroupVersionKind(va.VersionedKind))
	nsObj := plugincel.CreateNamespaceObject(ns)
	results, budget, err := cp.validations.ForInput(ctx, va, req,
		plugincel.OptionalVariableBindings{VersionedParams: param, Authorizer: authz}, nsObj, celconfig.RuntimeCELCostBudget)
	if err != nil {
		return onError(err)
	}
	msgs, _, _ := cp.messages.ForInput(ctx, va, req, plugincel.OptionalVariableBindings{VersionedParams: param}, nsObj, budget)
	var out []decision
	for i, r := range results {
		v := cp.policy.Spec.Validations[i]
		switch {
		case r.Error != nil:
			out = append(out, onError(r.Error)...)
		case r.EvalResult != celtypes.True:
			d := decision{reason: metav1.StatusReasonInvalid, message: failureMessage(v, msgs, i)}
			if v.Reason != nil {
				d.reason = *v.Reason
			}
			out = append(out, d)
		}
	}
	return out
}

// failureMessage is a failed validation's message: its
// messageExpression's (a one-line string of up to Kubernetes' limit), else
// its message, else its expression.
func failureMessage(v admissionregistrationv1.Validation, msgs []plugincel.EvaluationResult, i int) string {
	if i < len(msgs) && msgs[i].Error == nil && msgs[i].EvalResult != nil {
		if s, ok := msgs[i].EvalResult.Value().(string); ok {
			s = strings.TrimSpace(s)
			if s != "" && len(s) <= celconfig.MaxEvaluatedMessageExpressionSizeBytes && !strings.Contains(s, "\n") {
				return s
			}
		}
	}
	if m := strings.TrimSpace(v.Message); m != "" {
		return m
	}
	return "failed expression: " + strings.TrimSpace(v.Expression)
}

// params is the params a binding gives a policy: one nil param when the
// policy takes none (or the binding names none), none when they are
// missing and the binding allows that.
func (pa *policyAdmission) params(p *admissionregistrationv1.ValidatingAdmissionPolicy, b *admissionregistrationv1.ValidatingAdmissionPolicyBinding, reqNS string) ([]runtime.Object, error) {
	return policyParams(pa.s, p.Spec.ParamKind, b.Spec.ParamRef, reqNS)
}

// policyParams is the params ref gives a policy of paramKind pk (a
// validating or mutating one).
func policyParams(s *Server, pk *admissionregistrationv1.ParamKind, ref *admissionregistrationv1.ParamRef, reqNS string) ([]runtime.Object, error) {
	if pk == nil || ref == nil {
		return []runtime.Object{nil}, nil
	}
	res := s.kindResource(schema.FromAPIVersionAndKind(pk.APIVersion, pk.Kind))
	if res == nil {
		return nil, fmt.Errorf("paramKind kind `%v` not known", pk.String())
	}
	ns := ""
	switch {
	case res.namespaced && ref.Namespace != "":
		ns = ref.Namespace
	case res.namespaced && reqNS == "":
		return nil, errors.New("cannot use namespaced paramRef in policy binding that matches cluster-scoped resources")
	case res.namespaced:
		ns = reqNS
	case ref.Namespace != "":
		return nil, errors.New("paramRef.namespace must not be provided for a cluster-scoped `paramKind`")
	}
	params, err := readParams(s, res, ns, ref)
	if err != nil {
		return nil, err
	}
	if len(params) == 0 && ref.ParameterNotFoundAction != nil && *ref.ParameterNotFoundAction == admissionregistrationv1.DenyAction {
		return nil, errors.New("no params found for policy binding with `Deny` parameterNotFoundAction")
	}
	return params, nil
}

// readParams reads params from the store, by name or by selector: they
// are read at each write, so a param made just before is seen.
func readParams(s *Server, res *resource, ns string, ref *admissionregistrationv1.ParamRef) ([]runtime.Object, error) {
	if ref.Name != "" {
		kv, err := s.st.Get(res.key(ns, ref.Name))
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		obj, err := res.decodeStored(kv)
		if err != nil {
			return nil, err
		}
		return []runtime.Object{obj}, nil
	}
	sel, err := metav1.LabelSelectorAsSelector(ref.Selector)
	if err != nil {
		return nil, err
	}
	l, err := s.st.List(res.prefix(ns), store.ListOptions{})
	if err != nil {
		return nil, err
	}
	var out []runtime.Object
	for _, kv := range l.Items {
		obj, err := res.decodeStored(kv)
		if err != nil {
			continue
		}
		if m, ok := obj.(metav1.Object); ok && sel.Matches(labels.Set(m.GetLabels())) {
			out = append(out, obj)
		}
	}
	return out, nil
}

// kindResource is the stored resource of kind gvk, built-in or custom.
func (s *Server) kindResource(gvk schema.GroupVersionKind) *resource {
	for _, r := range s.allResources() {
		if r.gvk == gvk && r.serve == nil && r.handlers[""] == nil {
			return r
		}
	}
	return nil
}

// policyAuthorizer is the server's authorizer for CEL's authorizer
// variable: everything is allowed without one, as requests are.
type policyAuthorizer struct{ s *Server }

func (a policyAuthorizer) Authorize(ctx context.Context, at authorizer.Attributes) (authorizer.Decision, string, error) {
	if a.s.authorizer == nil {
		return authorizer.DecisionAllow, "", nil
	}
	var u User
	if info := at.GetUser(); info != nil {
		u = User{Name: info.GetName(), UID: info.GetUID(), Groups: info.GetGroups(), Extra: info.GetExtra()}
	}
	d, reason, err := a.s.authorizer.Authorize(ctx, Attributes{User: u, Verb: at.GetVerb(), APIGroup: at.GetAPIGroup(),
		APIVersion: at.GetAPIVersion(), Resource: at.GetResource(), Subres: at.GetSubresource(), Namespace: at.GetNamespace(),
		Name: at.GetName(), ResourceRequest: at.IsResourceRequest(), Path: at.GetPath()})
	switch d {
	case DecisionAllow:
		return authorizer.DecisionAllow, reason, err
	case DecisionDeny:
		return authorizer.DecisionDeny, reason, err
	}
	return authorizer.DecisionNoOpinion, reason, err
}

// namespaceLister reads namespaces from the store, for namespaceSelector.
type namespaceLister struct{ s *Server }

func (l namespaceLister) List(sel labels.Selector) ([]*corev1.Namespace, error) {
	page, err := l.s.st.List(l.s.namespaces.prefix(""), store.ListOptions{})
	if err != nil {
		return nil, err
	}
	var out []*corev1.Namespace
	for _, kv := range page.Items {
		obj, err := l.s.namespaces.decodeStored(kv)
		if err != nil {
			continue
		}
		if ns := obj.(*corev1.Namespace); sel.Matches(labels.Set(ns.Labels)) {
			out = append(out, ns)
		}
	}
	return out, nil
}

func (l namespaceLister) Get(name string) (*corev1.Namespace, error) {
	kv, err := l.s.st.Get(l.s.namespaces.key("", name))
	if errors.Is(err, store.ErrNotFound) {
		return nil, apierrors.NewNotFound(corev1.Resource("namespaces"), name)
	}
	if err != nil {
		return nil, err
	}
	obj, err := l.s.namespaces.decodeStored(kv)
	if err != nil {
		return nil, err
	}
	return obj.(*corev1.Namespace), nil
}

var _ corelisters.NamespaceLister = namespaceLister{}

// namespaceClient is the client the matcher asks when its lister misses
// a namespace: the lister reads the store, so it asks the store again.
// Only Namespaces().Get is implemented.
func namespaceClient(get func(string) (*corev1.Namespace, error)) kubernetes.Interface {
	return nsClient{get: get}
}

type nsClient struct {
	kubernetes.Interface
	get func(string) (*corev1.Namespace, error)
}

func (c nsClient) CoreV1() corev1client.CoreV1Interface { return nsCore{get: c.get} }

type nsCore struct {
	corev1client.CoreV1Interface
	get func(string) (*corev1.Namespace, error)
}

func (c nsCore) Namespaces() corev1client.NamespaceInterface { return nsGetter{get: c.get} }

type nsGetter struct {
	corev1client.NamespaceInterface
	get func(string) (*corev1.Namespace, error)
}

func (g nsGetter) Get(_ context.Context, name string, _ metav1.GetOptions) (*corev1.Namespace, error) {
	return g.get(name)
}
