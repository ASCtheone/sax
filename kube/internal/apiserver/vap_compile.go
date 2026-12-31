package apiserver

import (
	"fmt"
	"regexp"
	"sync"

	celgo "github.com/google/cel-go/cel"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"
	plugincel "k8s.io/apiserver/pkg/admission/plugin/cel"
	"k8s.io/apiserver/pkg/admission/plugin/webhook/matchconditions"
	apiservercel "k8s.io/apiserver/pkg/cel"
	"k8s.io/apiserver/pkg/cel/environment"
)

// This file compiles ValidatingAdmissionPolicies with
// k8s.io/apiserver/pkg/admission/plugin/cel, as the apiserver's
// ValidatingAdmissionPolicy plugin does. The plugin itself isn't used: it
// wants informers, a dynamic client and admission initializers, and
// links the webhook and egress code (grpc, OpenTelemetry).

var celIdent = regexp.MustCompile(`^[_a-zA-Z][_a-zA-Z0-9]*$`)

// policyEnvSet is Kubernetes' base CEL environment, with strict cost, made
// once.
var policyEnvSet = sync.OnceValue(func() *environment.EnvSet {
	return environment.MustBaseEnvSet(environment.DefaultCompatibilityVersion())
})

// celExpr is an expression and the types it may return.
type celExpr struct {
	expr  string
	types []*celgo.Type
}

func (e *celExpr) GetExpression() string      { return e.expr }
func (e *celExpr) ReturnTypes() []*celgo.Type { return e.types }

// celVariable is a policy's named variable.
type celVariable struct {
	celExpr
	name string
}

func (v *celVariable) GetName() string { return v.name }

func boolExpr(e string) *celExpr { return &celExpr{expr: e, types: []*celgo.Type{celgo.BoolType}} }

// compiledPolicy is a policy, ready to evaluate.
type compiledPolicy struct {
	policy      *admissionregistrationv1.ValidatingAdmissionPolicy
	validations plugincel.ConditionEvaluator
	messages    plugincel.ConditionEvaluator
	matcher     matchconditions.Matcher // nil without match conditions
	err         error                   // set when the compiler couldn't be made
}

// policyVars are the variables a policy's expressions see: params when it
// has a paramKind; authorizer but in messageExpressions.
func policyVars(p *admissionregistrationv1.ValidatingAdmissionPolicy, authz bool) plugincel.OptionalVariableDeclarations {
	return plugincel.OptionalVariableDeclarations{HasParams: p.Spec.ParamKind != nil, HasAuthorizer: authz}
}

// compilePolicy compiles p's expressions as stored ones: an expression's
// errors show when it is evaluated (validation refused new ones already).
func compilePolicy(p *admissionregistrationv1.ValidatingAdmissionPolicy) *compiledPolicy {
	cp := &compiledPolicy{policy: p}
	c, err := plugincel.NewCompositedCompiler(policyEnvSet())
	if err != nil {
		cp.err = err
		return cp
	}
	vars, msgVars := policyVars(p, true), policyVars(p, false)
	c.CompileAndStoreVariables(variables(p), vars, environment.StoredExpressions)
	valids := make([]plugincel.ExpressionAccessor, len(p.Spec.Validations))
	msgs := make([]plugincel.ExpressionAccessor, len(p.Spec.Validations))
	for i, v := range p.Spec.Validations {
		valids[i] = boolExpr(v.Expression)
		if v.MessageExpression != "" {
			msgs[i] = &celExpr{expr: v.MessageExpression, types: []*celgo.Type{celgo.StringType}}
		}
	}
	cp.validations = c.CompileCondition(valids, vars, environment.StoredExpressions)
	cp.messages = c.CompileCondition(msgs, msgVars, environment.StoredExpressions)
	if len(p.Spec.MatchConditions) > 0 {
		conds := make([]plugincel.ExpressionAccessor, len(p.Spec.MatchConditions))
		for i := range p.Spec.MatchConditions {
			conds[i] = (*matchconditions.MatchCondition)(&p.Spec.MatchConditions[i])
		}
		cp.matcher = matchconditions.NewMatcher(c.CompileCondition(conds, vars, environment.StoredExpressions),
			p.Spec.FailurePolicy, "policy", "validate", p.Name)
	}
	return cp
}

func variables(p *admissionregistrationv1.ValidatingAdmissionPolicy) []plugincel.NamedExpressionAccessor {
	out := make([]plugincel.NamedExpressionAccessor, len(p.Spec.Variables))
	for i, v := range p.Spec.Variables {
		out[i] = &celVariable{celExpr: celExpr{expr: v.Expression, types: []*celgo.Type{celgo.AnyType}}, name: v.Name}
	}
	return out
}

// validatePolicyExpressions compiles every expression of p, refusing
// those that don't compile; an expression old already had compiles in
// the stored-expressions environment, as in Kubernetes.
func validatePolicyExpressions(p, old *admissionregistrationv1.ValidatingAdmissionPolicy) field.ErrorList {
	c, err := plugincel.NewCompositedCompiler(policyEnvSet())
	if err != nil {
		return field.ErrorList{field.InternalError(field.NewPath("spec"), err)}
	}
	known := oldExpressions(old)
	mode := func(e string) environment.Type {
		if known[e] {
			return environment.StoredExpressions
		}
		return environment.NewExpressions
	}
	spec := field.NewPath("spec")
	vars, msgVars := policyVars(p, true), policyVars(p, false)
	var errs field.ErrorList
	check := func(path *field.Path, e plugincel.ExpressionAccessor, opts plugincel.OptionalVariableDeclarations) {
		if e.GetExpression() == "" {
			errs = append(errs, field.Required(path, ""))
			return
		}
		errs = append(errs, celFieldError(path, e.GetExpression(), c.CompileCELExpression(e, opts, mode(e.GetExpression())).Error)...)
	}
	for i, v := range variables(p) {
		path := spec.Child("variables").Index(i).Child("expression")
		if v.GetExpression() == "" {
			errs = append(errs, field.Required(path, ""))
			continue
		}
		errs = append(errs, celFieldError(path, v.GetExpression(), c.CompileAndStoreVariable(v, vars, mode(v.GetExpression())).Error)...)
	}
	for i := range p.Spec.MatchConditions {
		check(spec.Child("matchConditions").Index(i).Child("expression"), (*matchconditions.MatchCondition)(&p.Spec.MatchConditions[i]), vars)
	}
	for i, v := range p.Spec.Validations {
		vp := spec.Child("validations").Index(i)
		check(vp.Child("expression"), boolExpr(v.Expression), vars)
		if v.MessageExpression != "" {
			check(vp.Child("messageExpression"), &celExpr{expr: v.MessageExpression, types: []*celgo.Type{celgo.StringType}}, msgVars)
		}
	}
	for i, a := range p.Spec.AuditAnnotations {
		check(spec.Child("auditAnnotations").Index(i).Child("valueExpression"),
			&celExpr{expr: a.ValueExpression, types: []*celgo.Type{celgo.StringType, celgo.NullType}}, vars)
	}
	return errs
}

// oldExpressions is every expression of a stored policy.
func oldExpressions(old *admissionregistrationv1.ValidatingAdmissionPolicy) map[string]bool {
	known := map[string]bool{}
	if old == nil {
		return known
	}
	for _, v := range old.Spec.Variables {
		known[v.Expression] = true
	}
	for _, m := range old.Spec.MatchConditions {
		known[m.Expression] = true
	}
	for _, v := range old.Spec.Validations {
		known[v.Expression], known[v.MessageExpression] = true, true
	}
	for _, a := range old.Spec.AuditAnnotations {
		known[a.ValueExpression] = true
	}
	return known
}

// celFieldError is a compilation error as a field error, as Kubernetes
// reports it.
func celFieldError(p *field.Path, expr string, e *apiservercel.Error) field.ErrorList {
	if e == nil {
		return nil
	}
	switch e.Type {
	case apiservercel.ErrorTypeRequired:
		return field.ErrorList{field.Required(p, e.Detail)}
	case apiservercel.ErrorTypeInvalid:
		return field.ErrorList{field.Invalid(p, expr, e.Detail)}
	}
	return field.ErrorList{field.InternalError(p, fmt.Errorf("%s", e.Detail))}
}
