package apiserver

import (
	"context"
	"errors"
	"fmt"

	celgo "github.com/google/cel-go/cel"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/managedfields"
	"k8s.io/apiserver/pkg/admission"
	plugincel "k8s.io/apiserver/pkg/admission/plugin/cel"
	"k8s.io/apiserver/pkg/admission/plugin/policy/matching"
	"k8s.io/apiserver/pkg/admission/plugin/policy/mutating/patch"
	"k8s.io/apiserver/pkg/admission/plugin/webhook/matchconditions"
	celconfig "k8s.io/apiserver/pkg/apis/cel"
	"k8s.io/apiserver/pkg/cel/environment"
)

// This file evaluates MutatingAdmissionPolicies with
// k8s.io/apiserver's CEL compiler and patchers, as its
// MutatingAdmissionPolicy plugin does (the plugin itself wants
// informers and a dynamic client, as the validating one does).

// compiledMutatingPolicy is a policy, ready to evaluate.
type compiledMutatingPolicy struct {
	policy   *admissionregistrationv1.MutatingAdmissionPolicy
	compiler *plugincel.CompositedCompiler
	matcher  matchconditions.Matcher // nil without match conditions
	patchers []patch.Patcher         // one per mutation
	err      error                   // set when the compiler couldn't be made
}

// compileMutatingPolicy compiles p's expressions as stored ones, as
// Kubernetes' compilePolicy does: an expression's errors show when it
// is evaluated.
func compileMutatingPolicy(p *admissionregistrationv1.MutatingAdmissionPolicy) *compiledMutatingPolicy {
	cp := &compiledMutatingPolicy{policy: p}
	c, err := plugincel.NewCompositedCompiler(policyEnvSet())
	if err != nil {
		cp.err = err
		return cp
	}
	cp.compiler = c
	vars := mutatingVars(p, false)
	vs := make([]plugincel.NamedExpressionAccessor, len(p.Spec.Variables))
	for i, v := range p.Spec.Variables {
		vs[i] = &celVariable{celExpr: celExpr{expr: v.Expression, types: []*celgo.Type{celgo.AnyType}}, name: v.Name}
	}
	c.CompileAndStoreVariables(vs, vars, environment.StoredExpressions)
	if len(p.Spec.MatchConditions) > 0 {
		conds := make([]plugincel.ExpressionAccessor, len(p.Spec.MatchConditions))
		for i := range p.Spec.MatchConditions {
			conds[i] = (*matchconditions.MatchCondition)(&p.Spec.MatchConditions[i])
		}
		cp.matcher = matchconditions.NewMatcher(c.CompileCondition(conds, vars, environment.StoredExpressions),
			p.Spec.FailurePolicy, "policy", "validate", p.Name)
	}
	for _, m := range p.Spec.Mutations {
		a := mutationAccessor(m)
		switch a.(type) {
		case *patch.JSONPatchCondition:
			cp.patchers = append(cp.patchers, patch.NewJSONPatcher(c.CompileMutatingEvaluator(a, mutatingVars(p, true), environment.StoredExpressions)))
		case *patch.ApplyConfigurationCondition:
			cp.patchers = append(cp.patchers, patch.NewApplyConfigurationPatcher(c.CompileMutatingEvaluator(a, mutatingVars(p, true), environment.StoredExpressions)))
		}
	}
	return cp
}

// mutatingPolicyAdmission is the Admitter applying the mutating
// policies' bindings, in order; an IfNeeded policy runs again once when
// a later one changed the object.
type mutatingPolicyAdmission struct {
	s       *Server
	cache   *mutatingPolicyCache
	matcher *matching.Matcher
	logf    func(string, ...any)
}

func newMutatingPolicyAdmission(s *Server, cache *mutatingPolicyCache, logf func(string, ...any)) *mutatingPolicyAdmission {
	lister := namespaceLister{s: s}
	return &mutatingPolicyAdmission{s: s, cache: cache, logf: logf,
		matcher: matching.NewMatcher(lister, namespaceClient(lister.Get))}
}

func (*mutatingPolicyAdmission) Validate(context.Context, AdmissionRequest) error { return nil }

// mutation is one binding's run on a request: what it needs to patch.
type mutation struct {
	bp     boundMutatingPolicy
	gvr    schema.GroupVersionResource
	params []runtime.Object
	ns     *corev1.Namespace
}

func (ma *mutatingPolicyAdmission) Mutate(ctx context.Context, req AdmissionRequest) (runtime.Object, error) {
	if req.Object == nil || req.Operation == OpDelete || exemptFromWebhooks(req) {
		return nil, nil
	}
	bound := ma.cache.snapshot()
	if len(bound) == 0 {
		return nil, nil
	}
	res := ma.s.lookup(req.Resource.GroupVersion(), req.Resource.Resource)
	if res == nil {
		return nil, nil
	}
	attrs := admissionAttributes(req)
	va, err := admission.NewVersionedAttributes(attrs, req.Kind, objectInterfaces{})
	if err != nil {
		return nil, apierrors.NewInternalError(err)
	}
	env := patchEnv{res: res, types: typeConverterOf(res)}
	var again []mutation // the IfNeeded bindings run before the last change
	var ifNeeded []mutation
	for _, bp := range bound {
		m, err := ma.prepare(ctx, attrs, bp)
		if err != nil {
			if err = ma.failed(bp.policy.policy, bp.binding, err); err != nil {
				return nil, err
			}
		}
		if m == nil {
			continue
		}
		changed, err := ma.run(ctx, va, env, *m)
		if err != nil {
			return nil, err
		}
		if changed {
			again = ifNeeded
		}
		if bp.policy.policy.Spec.ReinvocationPolicy == admissionregistrationv1.IfNeededReinvocationPolicy {
			ifNeeded = append(ifNeeded, *m)
		}
	}
	for _, m := range again {
		if _, err := ma.run(ctx, va, env, m); err != nil {
			return nil, err
		}
	}
	if !va.Dirty {
		return nil, nil
	}
	return va.VersionedObject.Object(), nil
}

// prepare matches a binding to the request: nil if it doesn't apply.
func (ma *mutatingPolicyAdmission) prepare(ctx context.Context, attrs admission.Attributes, bp boundMutatingPolicy) (*mutation, error) {
	p := bp.policy.policy
	ok, gvr, _, err := ma.matcher.Matches(attrs, objectInterfaces{}, criteria{p.Spec.MatchConstraints})
	if err != nil || !ok {
		return nil, err
	}
	if bp.policy.err != nil {
		return nil, bp.policy.err
	}
	if mr := bp.binding.Spec.MatchResources; mr != nil {
		if ok, _, _, err := ma.matcher.Matches(attrs, objectInterfaces{}, criteria{mr}); err != nil || !ok {
			return nil, err
		}
	}
	params, err := policyParams(ma.s, p.Spec.ParamKind, bp.binding.Spec.ParamRef, attrs.GetNamespace())
	if err != nil {
		return nil, err
	}
	var ns *corev1.Namespace
	if attrs.GetNamespace() != "" && attrs.GetKind() != corev1.SchemeGroupVersion.WithKind("Namespace") {
		if ns, err = ma.matcher.GetNamespace(ctx, attrs.GetNamespace()); err != nil {
			return nil, err
		}
	}
	return &mutation{bp: bp, gvr: gvr, params: params, ns: ns}, nil
}

// run applies a binding's mutations with each param to va's object:
// whether they changed it.
func (ma *mutatingPolicyAdmission) run(ctx context.Context, va *admission.VersionedAttributes, env patchEnv, m mutation) (bool, error) {
	cp := m.bp.policy
	before := va.VersionedObject.Object()
	ctx = cp.compiler.CreateContext(ctx)
	authz := policyAuthorizer{s: ma.s}
	for _, param := range m.params {
		if cp.matcher != nil {
			r := cp.matcher.Match(ctx, va, param, authz)
			if r.Error != nil {
				if err := ma.failed(cp.policy, m.bp.binding, r.Error); err != nil {
					return false, err
				}
				continue
			}
			if !r.Matches {
				continue
			}
		}
		for _, p := range cp.patchers {
			out, err := p.Patch(ctx, patch.Request{MatchedResource: m.gvr, VersionedAttributes: va, ObjectInterfaces: env,
				OptionalVariables: plugincel.OptionalVariableBindings{VersionedParams: param, Authorizer: authz},
				Namespace:         m.ns, TypeConverter: env.types}, celconfig.RuntimeCELCostBudget)
			if err == nil {
				out, err = env.typed(out)
			}
			if err != nil {
				if err := ma.failed(cp.policy, m.bp.binding, err); err != nil {
					return false, err
				}
				continue
			}
			va.UpdateObject(out)
		}
	}
	return !apiequality.Semantic.DeepEqual(before, va.VersionedObject.Object()), nil
}

// failed is a mutation's error: nothing with failurePolicy Ignore
// (logged), else the request is refused, as Kubernetes refuses it.
func (ma *mutatingPolicyAdmission) failed(p *admissionregistrationv1.MutatingAdmissionPolicy,
	b *admissionregistrationv1.MutatingAdmissionPolicyBinding, err error) error {
	if failOpen(p) {
		ma.logf("mutating admission policy %s, binding %s: %v", p.Name, b.Name, err)
		return nil
	}
	var st apierrors.APIStatus
	if errors.As(err, &st) {
		return err
	}
	return apierrors.NewForbidden(schema.GroupResource{}, "",
		fmt.Errorf("policy '%s' with binding '%s' denied request: %w", p.Name, b.Name, err))
}

func failOpen(p *admissionregistrationv1.MutatingAdmissionPolicy) bool {
	return p.Spec.FailurePolicy != nil && *p.Spec.FailurePolicy == admissionregistrationv1.Ignore
}

// typeConverterOf is a kind's converter for ApplyConfigurations.
func typeConverterOf(res *resource) managedfields.TypeConverter {
	if res.custom != nil {
		if res.custom.types != nil {
			return res.custom.types
		}
		return managedfields.NewDeducedTypeConverter()
	}
	return builtinTypeConverter(res)
}

// patchEnv is what the patchers need of the request's kind: its Go
// type (JSON patches decode into it) and its type converter.
type patchEnv struct {
	res   *resource
	types managedfields.TypeConverter
}

// typed is a patcher's result as the kind's Go type (an
// ApplyConfiguration's is unstructured); a custom resource stays
// unstructured.
func (e patchEnv) typed(obj runtime.Object) (runtime.Object, error) {
	u, ok := obj.(*unstructured.Unstructured)
	if !ok || e.res.custom != nil {
		return obj, nil
	}
	out := e.res.newObj()
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, out); err != nil {
		return nil, fmt.Errorf("convert the mutated object: %w", err)
	}
	out.GetObjectKind().SetGroupVersionKind(e.res.gvk)
	return out, nil
}

func (e patchEnv) GetObjectCreater() runtime.ObjectCreater     { return e }
func (e patchEnv) GetObjectTyper() runtime.ObjectTyper         { return e }
func (e patchEnv) GetObjectDefaulter() runtime.ObjectDefaulter { return nil }
func (e patchEnv) GetObjectConvertor() runtime.ObjectConvertor { return nil }
func (e patchEnv) GetEquivalentResourceMapper() runtime.EquivalentResourceMapper {
	return noEquivalents
}

// New makes an object of the kind, for a JSON patch's result.
func (e patchEnv) New(gvk schema.GroupVersionKind) (runtime.Object, error) {
	if gvk != e.res.gvk {
		return nil, fmt.Errorf("kind %s is not %s", gvk, e.res.gvk)
	}
	if e.res.custom != nil {
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(gvk)
		return u, nil
	}
	return e.res.newObj(), nil
}

func (e patchEnv) ObjectKinds(runtime.Object) ([]schema.GroupVersionKind, bool, error) {
	return []schema.GroupVersionKind{e.res.gvk}, false, nil
}

func (e patchEnv) Recognizes(gvk schema.GroupVersionKind) bool { return gvk == e.res.gvk }
