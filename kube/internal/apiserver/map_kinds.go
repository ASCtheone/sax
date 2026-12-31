package apiserver

import (
	"errors"

	celgo "github.com/google/cel-go/cel"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	plugincel "k8s.io/apiserver/pkg/admission/plugin/cel"
	"k8s.io/apiserver/pkg/admission/plugin/policy/mutating/patch"
	"k8s.io/apiserver/pkg/admission/plugin/webhook/matchconditions"
	"k8s.io/apiserver/pkg/cel/environment"
)

// MutatingAdmissionPolicies (admissionregistration.k8s.io/v1, GA in
// Kubernetes 1.36) change objects with CEL: an ApplyConfiguration merged
// into the object, or a JSON patch.

func init() {
	register(mutatingAdmissionPolicies)
	register(mutatingAdmissionPolicyBindings)
}

func mutatingAdmissionPolicies() *resource {
	return &resource{
		gvk:    admissionGV.WithKind("MutatingAdmissionPolicy"),
		plural: "mutatingadmissionpolicies", singular: "mutatingadmissionpolicy",
		categories: []string{"api-extensions"},
		newObj:     func() runtime.Object { return &admissionregistrationv1.MutatingAdmissionPolicy{} },
		validName:  apivalidation.NameIsDNSSubdomain,
		hasSpec:    true,
		prepare: func(obj, _ runtime.Object) {
			defaultMutatingPolicy(obj.(*admissionregistrationv1.MutatingAdmissionPolicy))
		},
		validate: func(obj, old runtime.Object) field.ErrorList {
			o, _ := old.(*admissionregistrationv1.MutatingAdmissionPolicy)
			return validateMutatingPolicy(obj.(*admissionregistrationv1.MutatingAdmissionPolicy), o)
		},
		columns: []metav1.TableColumnDefinition{
			{Name: "Mutations", Type: "integer", Description: "The number of mutations."},
			{Name: "ParamKind", Type: "string", Description: "The kind of the policy's params."}},
		cells: func(obj runtime.Object) []any {
			p := obj.(*admissionregistrationv1.MutatingAdmissionPolicy)
			kind := "<unset>"
			if pk := p.Spec.ParamKind; pk != nil {
				kind = pk.APIVersion + "/" + pk.Kind
			}
			return []any{int64(len(p.Spec.Mutations)), kind}
		},
	}
}

func mutatingAdmissionPolicyBindings() *resource {
	return &resource{
		gvk:    admissionGV.WithKind("MutatingAdmissionPolicyBinding"),
		plural: "mutatingadmissionpolicybindings", singular: "mutatingadmissionpolicybinding",
		categories: []string{"api-extensions"},
		newObj:     func() runtime.Object { return &admissionregistrationv1.MutatingAdmissionPolicyBinding{} },
		validName:  apivalidation.NameIsDNSSubdomain,
		hasSpec:    true,
		prepare: func(obj, _ runtime.Object) {
			defaultMatch(obj.(*admissionregistrationv1.MutatingAdmissionPolicyBinding).Spec.MatchResources)
		},
		validate: func(obj, _ runtime.Object) field.ErrorList {
			return validateMutatingBinding(obj.(*admissionregistrationv1.MutatingAdmissionPolicyBinding).Spec)
		},
		columns: []metav1.TableColumnDefinition{
			{Name: "PolicyName", Type: "string", Description: "The policy bound."},
			{Name: "ParamRef", Type: "string", Description: "The params, as namespace/name."}},
		cells: func(obj runtime.Object) []any {
			b := obj.(*admissionregistrationv1.MutatingAdmissionPolicyBinding)
			ref := "<unset>"
			if r := b.Spec.ParamRef; r != nil {
				ns, name := r.Namespace, r.Name
				if ns == "" {
					ns = "*"
				}
				if name == "" {
					name = "*"
				}
				ref = ns + "/" + name
			}
			return []any{b.Spec.PolicyName, ref}
		},
	}
}

func defaultMutatingPolicy(p *admissionregistrationv1.MutatingAdmissionPolicy) {
	if p.Spec.FailurePolicy == nil {
		fail := admissionregistrationv1.Fail
		p.Spec.FailurePolicy = &fail
	}
	defaultMatch(p.Spec.MatchConstraints)
}

var reinvocationPolicies = []string{string(admissionregistrationv1.NeverReinvocationPolicy), string(admissionregistrationv1.IfNeededReinvocationPolicy)}

func validateMutatingPolicy(p, old *admissionregistrationv1.MutatingAdmissionPolicy) field.ErrorList {
	spec := field.NewPath("spec")
	var errs field.ErrorList
	if fp := p.Spec.FailurePolicy; fp != nil && *fp != admissionregistrationv1.Fail && *fp != admissionregistrationv1.Ignore {
		errs = append(errs, field.NotSupported(spec.Child("failurePolicy"), *fp, []string{"Fail", "Ignore"}))
	}
	if rp := p.Spec.ReinvocationPolicy; rp != admissionregistrationv1.NeverReinvocationPolicy && rp != admissionregistrationv1.IfNeededReinvocationPolicy {
		errs = append(errs, field.NotSupported(spec.Child("reinvocationPolicy"), rp, reinvocationPolicies))
	}
	if pk := p.Spec.ParamKind; pk != nil {
		errs = append(errs, validateParamKind(pk, spec.Child("paramKind"))...)
	}
	if p.Spec.MatchConstraints == nil {
		errs = append(errs, field.Required(spec.Child("matchConstraints"), ""))
	} else {
		mp := spec.Child("matchConstraints")
		errs = append(errs, validateMatch(p.Spec.MatchConstraints, mp)...)
		if len(p.Spec.MatchConstraints.ResourceRules) == 0 {
			errs = append(errs, field.Required(mp.Child("resourceRules"), ""))
		}
	}
	if len(p.Spec.Mutations) == 0 {
		errs = append(errs, field.Required(spec.Child("mutations"), "mutations must contain at least one item"))
	}
	errs = append(errs, validateMutations(p.Spec.Mutations, spec.Child("mutations"))...)
	errs = append(errs, validateNames(admissionregistrationv1.ValidatingAdmissionPolicySpec{
		Variables: p.Spec.Variables, MatchConditions: p.Spec.MatchConditions})...)
	if len(errs) > 0 {
		return errs
	}
	return validateMutatingExpressions(p, old)
}

func validateMutations(ms []admissionregistrationv1.Mutation, p *field.Path) field.ErrorList {
	var errs field.ErrorList
	for i, m := range ms {
		mp := p.Index(i)
		switch m.PatchType {
		case admissionregistrationv1.PatchTypeApplyConfiguration:
			if m.ApplyConfiguration == nil {
				errs = append(errs, field.Required(mp.Child("applyConfiguration"), "applyConfiguration is required when patchType is ApplyConfiguration"))
			}
			if m.JSONPatch != nil {
				errs = append(errs, field.Forbidden(mp.Child("jsonPatch"), "jsonPatch is forbidden when patchType is ApplyConfiguration"))
			}
		case admissionregistrationv1.PatchTypeJSONPatch:
			if m.JSONPatch == nil {
				errs = append(errs, field.Required(mp.Child("jsonPatch"), "jsonPatch is required when patchType is JSONPatch"))
			}
			if m.ApplyConfiguration != nil {
				errs = append(errs, field.Forbidden(mp.Child("applyConfiguration"), "applyConfiguration is forbidden when patchType is JSONPatch"))
			}
		case "":
			errs = append(errs, field.Required(mp.Child("patchType"), ""))
		default:
			errs = append(errs, field.NotSupported(mp.Child("patchType"), m.PatchType, []string{"ApplyConfiguration", "JSONPatch"}))
		}
	}
	return errs
}

func validateMutatingBinding(s admissionregistrationv1.MutatingAdmissionPolicyBindingSpec) field.ErrorList {
	spec := field.NewPath("spec")
	var errs field.ErrorList
	if s.PolicyName == "" {
		errs = append(errs, field.Required(spec.Child("policyName"), ""))
	} else {
		for _, msg := range validation.IsDNS1123Subdomain(s.PolicyName) {
			errs = append(errs, field.Invalid(spec.Child("policyName"), s.PolicyName, msg))
		}
	}
	if r := s.ParamRef; r != nil {
		errs = append(errs, validateParamRef(r, spec.Child("paramRef"))...)
	}
	if s.MatchResources != nil {
		errs = append(errs, validateMatch(s.MatchResources, spec.Child("matchResources"))...)
	}
	return errs
}

// mutatingVars are the variables a mutating policy's expressions see.
func mutatingVars(p *admissionregistrationv1.MutatingAdmissionPolicy, patchTypes bool) plugincel.OptionalVariableDeclarations {
	return plugincel.OptionalVariableDeclarations{HasParams: p.Spec.ParamKind != nil, HasAuthorizer: true, HasPatchTypes: patchTypes}
}

// mutationAccessor is a mutation's expression, typed by its patch type.
func mutationAccessor(m admissionregistrationv1.Mutation) plugincel.ExpressionAccessor {
	switch {
	case m.PatchType == admissionregistrationv1.PatchTypeJSONPatch && m.JSONPatch != nil:
		return &patch.JSONPatchCondition{Expression: m.JSONPatch.Expression}
	case m.PatchType == admissionregistrationv1.PatchTypeApplyConfiguration && m.ApplyConfiguration != nil:
		return &patch.ApplyConfigurationCondition{Expression: m.ApplyConfiguration.Expression}
	}
	return nil
}

// validateMutatingExpressions compiles p's expressions; those old had
// already compile as stored ones.
func validateMutatingExpressions(p, old *admissionregistrationv1.MutatingAdmissionPolicy) field.ErrorList {
	c, err := plugincel.NewCompositedCompiler(policyEnvSet())
	if err != nil {
		return field.ErrorList{field.InternalError(field.NewPath("spec"), err)}
	}
	known := map[string]bool{}
	if old != nil {
		for _, v := range old.Spec.Variables {
			known[v.Expression] = true
		}
		for _, m := range old.Spec.MatchConditions {
			known[m.Expression] = true
		}
		for _, m := range old.Spec.Mutations {
			if a := mutationAccessor(m); a != nil {
				known[a.GetExpression()] = true
			}
		}
	}
	mode := func(e string) environment.Type {
		if known[e] {
			return environment.StoredExpressions
		}
		return environment.NewExpressions
	}
	spec := field.NewPath("spec")
	vars := mutatingVars(p, false)
	var errs field.ErrorList
	for i, v := range p.Spec.Variables {
		path := spec.Child("variables").Index(i).Child("expression")
		if v.Expression == "" {
			errs = append(errs, field.Required(path, ""))
			continue
		}
		acc := &celVariable{celExpr: celExpr{expr: v.Expression, types: []*celgo.Type{celgo.AnyType}}, name: v.Name}
		errs = append(errs, celFieldError(path, v.Expression, c.CompileAndStoreVariable(acc, vars, mode(v.Expression)).Error)...)
	}
	for i := range p.Spec.MatchConditions {
		path := spec.Child("matchConditions").Index(i).Child("expression")
		mc := (*matchconditions.MatchCondition)(&p.Spec.MatchConditions[i])
		if mc.Expression == "" {
			errs = append(errs, field.Required(path, ""))
			continue
		}
		errs = append(errs, celFieldError(path, mc.Expression, c.CompileCELExpression(mc, vars, mode(mc.Expression)).Error)...)
	}
	for i, m := range p.Spec.Mutations {
		a := mutationAccessor(m)
		path := spec.Child("mutations").Index(i).Child("applyConfiguration", "expression")
		if m.PatchType == admissionregistrationv1.PatchTypeJSONPatch {
			path = spec.Child("mutations").Index(i).Child("jsonPatch", "expression")
		}
		if a.GetExpression() == "" {
			errs = append(errs, field.Required(path, ""))
			continue
		}
		ev := c.CompileMutatingEvaluator(a, mutatingVars(p, true), mode(a.GetExpression()))
		if cerrs := ev.CompilationErrors(); len(cerrs) > 0 {
			errs = append(errs, field.Invalid(path, a.GetExpression(), errors.Join(cerrs...).Error()))
		}
	}
	return errs
}
