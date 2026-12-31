package apiserver

import (
	"slices"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	metav1validation "k8s.io/apimachinery/pkg/apis/meta/v1/validation"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

func init() {
	register(validatingAdmissionPolicies)
	register(validatingAdmissionPolicyBindings)
}

var admissionGV = admissionregistrationv1.SchemeGroupVersion

func validatingAdmissionPolicies() *resource {
	return &resource{
		gvk: admissionGV.WithKind("ValidatingAdmissionPolicy"), plural: "validatingadmissionpolicies", singular: "validatingadmissionpolicy",
		categories: []string{"api-extensions"},
		newObj:     func() runtime.Object { return &admissionregistrationv1.ValidatingAdmissionPolicy{} },
		validName:  apivalidation.NameIsDNSSubdomain,
		status:     true, hasSpec: true,
		prepare: func(obj, _ runtime.Object) { defaultPolicy(obj.(*admissionregistrationv1.ValidatingAdmissionPolicy)) },
		validate: func(obj, old runtime.Object) field.ErrorList {
			o, _ := old.(*admissionregistrationv1.ValidatingAdmissionPolicy)
			return validatePolicy(obj.(*admissionregistrationv1.ValidatingAdmissionPolicy), o)
		},
		columns: []metav1.TableColumnDefinition{
			{Name: "Validations", Type: "integer", Description: "The number of validations."},
			{Name: "ParamKind", Type: "string", Description: "The kind of the policy's params."}},
		cells: func(obj runtime.Object) []any {
			p := obj.(*admissionregistrationv1.ValidatingAdmissionPolicy)
			kind := "<unset>"
			if pk := p.Spec.ParamKind; pk != nil {
				kind = pk.APIVersion + "/" + pk.Kind
			}
			return []any{int64(len(p.Spec.Validations)), kind}
		},
	}
}

func validatingAdmissionPolicyBindings() *resource {
	return &resource{
		gvk:    admissionGV.WithKind("ValidatingAdmissionPolicyBinding"),
		plural: "validatingadmissionpolicybindings", singular: "validatingadmissionpolicybinding",
		categories: []string{"api-extensions"},
		newObj:     func() runtime.Object { return &admissionregistrationv1.ValidatingAdmissionPolicyBinding{} },
		validName:  apivalidation.NameIsDNSSubdomain,
		hasSpec:    true,
		prepare: func(obj, _ runtime.Object) {
			defaultMatch(obj.(*admissionregistrationv1.ValidatingAdmissionPolicyBinding).Spec.MatchResources)
		},
		validate: func(obj, _ runtime.Object) field.ErrorList {
			return validateBindingSpec(obj.(*admissionregistrationv1.ValidatingAdmissionPolicyBinding).Spec)
		},
		columns: []metav1.TableColumnDefinition{
			{Name: "PolicyName", Type: "string", Description: "The policy bound."},
			{Name: "ParamRef", Type: "string", Description: "The params, as namespace/name."}},
		cells: func(obj runtime.Object) []any {
			b := obj.(*admissionregistrationv1.ValidatingAdmissionPolicyBinding)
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

// defaultPolicy fills in Kubernetes' defaults.
func defaultPolicy(p *admissionregistrationv1.ValidatingAdmissionPolicy) {
	if p.Spec.FailurePolicy == nil {
		fail := admissionregistrationv1.Fail
		p.Spec.FailurePolicy = &fail
	}
	defaultMatch(p.Spec.MatchConstraints)
}

func defaultMatch(m *admissionregistrationv1.MatchResources) {
	if m == nil {
		return
	}
	if m.MatchPolicy == nil {
		eq := admissionregistrationv1.Equivalent
		m.MatchPolicy = &eq
	}
	if m.NamespaceSelector == nil {
		m.NamespaceSelector = &metav1.LabelSelector{}
	}
	if m.ObjectSelector == nil {
		m.ObjectSelector = &metav1.LabelSelector{}
	}
	for _, rules := range [][]admissionregistrationv1.NamedRuleWithOperations{m.ResourceRules, m.ExcludeResourceRules} {
		for i := range rules {
			if rules[i].Scope == nil {
				all := admissionregistrationv1.AllScopes
				rules[i].Scope = &all
			}
		}
	}
}

func validatePolicy(p, old *admissionregistrationv1.ValidatingAdmissionPolicy) field.ErrorList {
	spec := field.NewPath("spec")
	var errs field.ErrorList
	if fp := p.Spec.FailurePolicy; fp != nil && *fp != admissionregistrationv1.Fail && *fp != admissionregistrationv1.Ignore {
		errs = append(errs, field.NotSupported(spec.Child("failurePolicy"), *fp, []string{"Fail", "Ignore"}))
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
	if len(p.Spec.Validations) == 0 && len(p.Spec.AuditAnnotations) == 0 {
		errs = append(errs, field.Required(spec.Child("validations"), "validations or auditAnnotations must contain at least one item"))
	}
	errs = append(errs, validateNames(p.Spec)...)
	if len(errs) > 0 {
		return errs
	}
	return validatePolicyExpressions(p, old)
}

func validateParamKind(pk *admissionregistrationv1.ParamKind, p *field.Path) field.ErrorList {
	var errs field.ErrorList
	if pk.APIVersion == "" {
		errs = append(errs, field.Required(p.Child("apiVersion"), ""))
	} else if gv, err := schema.ParseGroupVersion(pk.APIVersion); err != nil || gv.Version == "" {
		errs = append(errs, field.Invalid(p.Child("apiVersion"), pk.APIVersion, "must be a valid group/version"))
	}
	if pk.Kind == "" {
		errs = append(errs, field.Required(p.Child("kind"), ""))
	}
	return errs
}

// validateNames checks the names of variables, match conditions and
// audit annotations, before anything compiles.
func validateNames(s admissionregistrationv1.ValidatingAdmissionPolicySpec) field.ErrorList {
	spec := field.NewPath("spec")
	var errs field.ErrorList
	seen := map[string]bool{}
	for i, v := range s.Variables {
		vp := spec.Child("variables").Index(i)
		if v.Name == "" {
			errs = append(errs, field.Required(vp.Child("name"), ""))
		} else if !celIdent.MatchString(v.Name) {
			errs = append(errs, field.Invalid(vp.Child("name"), v.Name, "name is not a valid CEL identifier"))
		} else if seen[v.Name] {
			errs = append(errs, field.Duplicate(vp.Child("name"), v.Name))
		}
		seen[v.Name] = true
	}
	conds := map[string]bool{}
	for i, c := range s.MatchConditions {
		cp := spec.Child("matchConditions").Index(i)
		for _, msg := range validation.IsQualifiedName(c.Name) {
			errs = append(errs, field.Invalid(cp.Child("name"), c.Name, msg))
		}
		if conds[c.Name] {
			errs = append(errs, field.Duplicate(cp.Child("name"), c.Name))
		}
		conds[c.Name] = true
	}
	keys := map[string]bool{}
	for i, a := range s.AuditAnnotations {
		ap := spec.Child("auditAnnotations").Index(i)
		if a.Key == "" {
			errs = append(errs, field.Required(ap.Child("key"), ""))
		} else if keys[a.Key] {
			errs = append(errs, field.Duplicate(ap.Child("key"), a.Key))
		}
		keys[a.Key] = true
	}
	for i, v := range s.Validations {
		vp := spec.Child("validations").Index(i)
		if r := v.Reason; r != nil && !slices.Contains(policyReasons, *r) {
			errs = append(errs, field.NotSupported(vp.Child("reason"), *r, []string{"Unauthorized", "Forbidden", "Invalid", "RequestEntityTooLarge"}))
		}
		if newlines.MatchString(v.Message) {
			errs = append(errs, field.Invalid(vp.Child("message"), v.Message, "message must not contain line breaks"))
		}
	}
	return errs
}

var policyReasons = []metav1.StatusReason{metav1.StatusReasonUnauthorized, metav1.StatusReasonForbidden,
	metav1.StatusReasonInvalid, metav1.StatusReasonRequestEntityTooLarge}

var ruleOperations = []string{"*", "CREATE", "UPDATE", "DELETE", "CONNECT"}

// validateMatch checks match resources: selectors, match policy and
// rules.
func validateMatch(m *admissionregistrationv1.MatchResources, p *field.Path) field.ErrorList {
	var errs field.ErrorList
	opts := metav1validation.LabelSelectorValidationOptions{}
	if m.NamespaceSelector != nil {
		errs = append(errs, metav1validation.ValidateLabelSelector(m.NamespaceSelector, opts, p.Child("namespaceSelector"))...)
	}
	if m.ObjectSelector != nil {
		errs = append(errs, metav1validation.ValidateLabelSelector(m.ObjectSelector, opts, p.Child("objectSelector"))...)
	}
	if mp := m.MatchPolicy; mp != nil && *mp != admissionregistrationv1.Exact && *mp != admissionregistrationv1.Equivalent {
		errs = append(errs, field.NotSupported(p.Child("matchPolicy"), *mp, []string{"Equivalent", "Exact"}))
	}
	errs = append(errs, validateMatchRules(m.ResourceRules, p.Child("resourceRules"))...)
	return append(errs, validateMatchRules(m.ExcludeResourceRules, p.Child("excludeResourceRules"))...)
}

func validateMatchRules(rules []admissionregistrationv1.NamedRuleWithOperations, p *field.Path) field.ErrorList {
	var errs field.ErrorList
	for i, r := range rules {
		rp := p.Index(i)
		required := map[string][]string{"operations": nil, "apiGroups": r.APIGroups, "apiVersions": r.APIVersions, "resources": r.Resources}
		for _, op := range r.Operations {
			required["operations"] = append(required["operations"], string(op))
			if !slices.Contains(ruleOperations, string(op)) {
				errs = append(errs, field.NotSupported(rp.Child("operations"), op, ruleOperations))
			}
		}
		for _, name := range []string{"operations", "apiGroups", "apiVersions", "resources"} {
			if len(required[name]) == 0 {
				errs = append(errs, field.Required(rp.Child(name), ""))
			}
		}
		if s := r.Scope; s != nil && !slices.Contains([]admissionregistrationv1.ScopeType{"*", "Cluster", "Namespaced"}, *s) {
			errs = append(errs, field.NotSupported(rp.Child("scope"), *s, []string{"*", "Cluster", "Namespaced"}))
		}
	}
	return errs
}

func validateBindingSpec(s admissionregistrationv1.ValidatingAdmissionPolicyBindingSpec) field.ErrorList {
	spec := field.NewPath("spec")
	var errs field.ErrorList
	if s.PolicyName == "" {
		errs = append(errs, field.Required(spec.Child("policyName"), ""))
	} else {
		for _, msg := range validation.IsDNS1123Subdomain(s.PolicyName) {
			errs = append(errs, field.Invalid(spec.Child("policyName"), s.PolicyName, msg))
		}
	}
	errs = append(errs, validateActions(s.ValidationActions, spec.Child("validationActions"))...)
	if r := s.ParamRef; r != nil {
		errs = append(errs, validateParamRef(r, spec.Child("paramRef"))...)
	}
	if s.MatchResources != nil {
		errs = append(errs, validateMatch(s.MatchResources, spec.Child("matchResources"))...)
	}
	return errs
}

func validateActions(actions []admissionregistrationv1.ValidationAction, p *field.Path) field.ErrorList {
	if len(actions) == 0 {
		return field.ErrorList{field.Required(p, "at least one validation action is required")}
	}
	var errs field.ErrorList
	seen := map[admissionregistrationv1.ValidationAction]bool{}
	for i, a := range actions {
		switch {
		case !slices.Contains([]admissionregistrationv1.ValidationAction{"Deny", "Warn", "Audit"}, a):
			errs = append(errs, field.NotSupported(p.Index(i), a, []string{"Audit", "Deny", "Warn"}))
		case seen[a]:
			errs = append(errs, field.Duplicate(p.Index(i), a))
		}
		seen[a] = true
	}
	if seen[admissionregistrationv1.Deny] && seen[admissionregistrationv1.Warn] {
		errs = append(errs, field.Invalid(p, actions, "must not contain both Deny and Warn (repeating the same validation failure information in the API response and headers serves no purpose)"))
	}
	return errs
}

func validateParamRef(r *admissionregistrationv1.ParamRef, p *field.Path) field.ErrorList {
	var errs field.ErrorList
	switch {
	case r.Name != "" && r.Selector != nil:
		errs = append(errs, field.Forbidden(p.Child("name"), "name and selector are mutually exclusive"))
	case r.Name == "" && r.Selector == nil:
		errs = append(errs, field.Required(p, "one of name or selector must be specified"))
	}
	if r.Name != "" {
		for _, msg := range apivalidation.NameIsDNSSubdomain(r.Name, false) {
			errs = append(errs, field.Invalid(p.Child("name"), r.Name, msg))
		}
	}
	if r.Namespace != "" {
		for _, msg := range apivalidation.ValidateNamespaceName(r.Namespace, false) {
			errs = append(errs, field.Invalid(p.Child("namespace"), r.Namespace, msg))
		}
	}
	if r.Selector != nil {
		errs = append(errs, metav1validation.ValidateLabelSelector(r.Selector, metav1validation.LabelSelectorValidationOptions{}, p.Child("selector"))...)
	}
	switch a := r.ParameterNotFoundAction; {
	case a == nil:
		errs = append(errs, field.Required(p.Child("parameterNotFoundAction"), ""))
	case *a != admissionregistrationv1.DenyAction && *a != admissionregistrationv1.AllowAction:
		errs = append(errs, field.NotSupported(p.Child("parameterNotFoundAction"), *a, []string{"Allow", "Deny"}))
	}
	return errs
}
