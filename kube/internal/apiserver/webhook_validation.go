package apiserver

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	metav1validation "k8s.io/apimachinery/pkg/apis/meta/v1/validation"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	celplugin "k8s.io/apiserver/pkg/admission/plugin/cel"
	"k8s.io/apiserver/pkg/admission/plugin/webhook/matchconditions"
	"k8s.io/apiserver/pkg/cel/environment"
)

// Kubernetes' limits on a webhook.
const (
	webhookMaxTimeout         = 30
	webhookMaxMatchConditions = 64
)

// webhookCELEnv is the CEL environment matchConditions compile in, made
// once: making it is slow.
var webhookCELEnv = sync.OnceValue(func() *environment.EnvSet {
	return environment.MustBaseEnvSet(environment.DefaultCompatibilityVersion())
})

// validateWebhooks is Kubernetes' validation of a configuration's
// webhooks (admissionregistration/v1).
func validateWebhooks(hooks []webhookSpec) field.ErrorList {
	var errs field.ErrorList
	names := sets.New[string]()
	for i, h := range hooks {
		p := field.NewPath("webhooks").Index(i)
		if names.Has(h.Name) {
			errs = append(errs, field.Duplicate(p.Child("name"), h.Name))
		}
		names.Insert(h.Name)
		errs = append(errs, validateWebhook(h, p)...)
	}
	return errs
}

func validateWebhook(h webhookSpec, p *field.Path) field.ErrorList {
	errs := validateWebhookName(h.Name, p.Child("name"))
	for j, r := range h.Rules {
		errs = append(errs, validateWebhookRule(r, p.Child("rules").Index(j))...)
	}
	errs = append(errs, validateEnum(p.Child("failurePolicy"), h.FailurePolicy, admissionregistrationv1.Fail, admissionregistrationv1.Ignore)...)
	errs = append(errs, validateEnum(p.Child("matchPolicy"), h.MatchPolicy, admissionregistrationv1.Exact, admissionregistrationv1.Equivalent)...)
	if h.SideEffects == nil {
		errs = append(errs, field.Required(p.Child("sideEffects"), "must specify one of None, NoneOnDryRun"))
	} else {
		errs = append(errs, validateEnum(p.Child("sideEffects"), h.SideEffects, admissionregistrationv1.SideEffectClassNone, admissionregistrationv1.SideEffectClassNoneOnDryRun)...)
	}
	if t := h.TimeoutSeconds; t != nil && (*t < 1 || *t > webhookMaxTimeout) {
		errs = append(errs, field.Invalid(p.Child("timeoutSeconds"), *t, fmt.Sprintf("the timeout value must be between 1 and %d seconds", webhookMaxTimeout)))
	}
	if h.ReinvocationPolicy != nil {
		errs = append(errs, validateEnum(p.Child("reinvocationPolicy"), h.ReinvocationPolicy, admissionregistrationv1.NeverReinvocationPolicy, admissionregistrationv1.IfNeededReinvocationPolicy)...)
	}
	errs = append(errs, validateReviewVersions(h.AdmissionReviewVersions, p.Child("admissionReviewVersions"))...)
	opts := metav1validation.LabelSelectorValidationOptions{}
	if h.NamespaceSelector != nil {
		errs = append(errs, metav1validation.ValidateLabelSelector(h.NamespaceSelector, opts, p.Child("namespaceSelector"))...)
	}
	if h.ObjectSelector != nil {
		errs = append(errs, metav1validation.ValidateLabelSelector(h.ObjectSelector, opts, p.Child("objectSelector"))...)
	}
	errs = append(errs, validateClientConfig(h.ClientConfig, p.Child("clientConfig"))...)
	return append(errs, validateMatchConditions(h.MatchConditions, p.Child("matchConditions"))...)
}

// validateWebhookName: a domain of three segments or more, as Kubernetes
// asks, so that names don't clash across vendors.
func validateWebhookName(name string, p *field.Path) field.ErrorList {
	if name == "" {
		return field.ErrorList{field.Required(p, "")}
	}
	var errs field.ErrorList
	for _, msg := range validation.IsDNS1123Subdomain(name) {
		errs = append(errs, field.Invalid(p, name, msg))
	}
	if len(strings.Split(name, ".")) < 3 {
		errs = append(errs, field.Invalid(p, name, "should be a domain with at least three segments separated by dots"))
	}
	return errs
}

func validateEnum[T ~string](p *field.Path, v *T, allowed ...T) field.ErrorList {
	if v == nil || slices.Contains(allowed, *v) {
		return nil
	}
	names := make([]string, len(allowed))
	for i, a := range allowed {
		names[i] = string(a)
	}
	return field.ErrorList{field.NotSupported(p, *v, names)}
}

var webhookOperations = []admissionregistrationv1.OperationType{admissionregistrationv1.OperationAll,
	admissionregistrationv1.Create, admissionregistrationv1.Update, admissionregistrationv1.Delete, admissionregistrationv1.Connect}

func validateWebhookRule(r admissionregistrationv1.RuleWithOperations, p *field.Path) field.ErrorList {
	var errs field.ErrorList
	if len(r.Operations) == 0 {
		errs = append(errs, field.Required(p.Child("operations"), ""))
	}
	if len(r.Operations) > 1 && slices.Contains(r.Operations, admissionregistrationv1.OperationAll) {
		errs = append(errs, field.Invalid(p.Child("operations"), r.Operations, "if '*' is present, must not specify other operations"))
	}
	for i, op := range r.Operations {
		errs = append(errs, validateEnum(p.Child("operations").Index(i), &op, webhookOperations...)...)
	}
	errs = append(errs, validateRuleList(r.APIGroups, p.Child("apiGroups"), true)...)
	errs = append(errs, validateRuleList(r.APIVersions, p.Child("apiVersions"), false)...)
	errs = append(errs, validateRuleResources(r.Resources, p.Child("resources"))...)
	if r.Scope != nil {
		errs = append(errs, validateEnum(p.Child("scope"), r.Scope, admissionregistrationv1.ClusterScope,
			admissionregistrationv1.NamespacedScope, admissionregistrationv1.AllScopes)...)
	}
	return errs
}

// validateRuleList checks apiGroups ("" is the core group) or
// apiVersions: required, and "*" alone.
func validateRuleList(items []string, p *field.Path, emptyOK bool) field.ErrorList {
	if len(items) == 0 {
		return field.ErrorList{field.Required(p, "")}
	}
	var errs field.ErrorList
	if len(items) > 1 && slices.Contains(items, "*") {
		errs = append(errs, field.Invalid(p, items, "if '*' is present, must not specify other API groups or versions"))
	}
	for i, it := range items {
		if it == "" && !emptyOK {
			errs = append(errs, field.Required(p.Index(i), ""))
		}
	}
	return errs
}

// validateRuleResources is Kubernetes' check of a rule's resources and
// subresources, with their wildcards.
func validateRuleResources(resources []string, p *field.Path) field.ErrorList {
	if len(resources) == 0 {
		return field.ErrorList{field.Required(p, "")}
	}
	var errs field.ErrorList
	wildSubs, wildRes := sets.New[string](), sets.New[string]()
	double, single, plain := false, false, false
	for i, rs := range resources {
		if rs == "" {
			errs = append(errs, field.Required(p.Index(i), ""))
			continue
		}
		double = double || rs == "*/*"
		single = single || rs == "*"
		res, sub, ok := strings.Cut(rs, "/")
		if !ok {
			plain = plain || rs != "*"
			continue
		}
		if wildSubs.Has(res) {
			errs = append(errs, field.Invalid(p.Index(i), rs, fmt.Sprintf("if '%s/*' is present, must not specify %s", res, rs)))
		}
		if wildRes.Has(sub) {
			errs = append(errs, field.Invalid(p.Index(i), rs, fmt.Sprintf("if '*/%s' is present, must not specify %s", sub, rs)))
		}
		if sub == "*" {
			wildSubs.Insert(res)
		}
		if res == "*" {
			wildRes.Insert(sub)
		}
	}
	if len(resources) > 1 && double {
		errs = append(errs, field.Invalid(p, resources, "if '*/*' is present, must not specify other resources"))
	}
	if single && plain {
		errs = append(errs, field.Invalid(p, resources, "if '*' is present, must not specify other resources without subresources"))
	}
	return errs
}

func validateReviewVersions(versions []string, p *field.Path) field.ErrorList {
	if len(versions) == 0 {
		return field.ErrorList{field.Required(p, "must specify one of v1, v1beta1")}
	}
	var errs field.ErrorList
	seen := sets.New[string]()
	for i, v := range versions {
		for _, msg := range validation.IsDNS1035Label(v) {
			errs = append(errs, field.Invalid(p.Index(i), v, msg))
		}
		if seen.Has(v) {
			errs = append(errs, field.Invalid(p.Index(i), v, "duplicate version"))
		}
		seen.Insert(v)
	}
	if !seen.Has("v1") && !seen.Has("v1beta1") {
		errs = append(errs, field.Invalid(p, versions, "must include at least one of v1, v1beta1"))
	}
	return errs
}

func validateClientConfig(cc admissionregistrationv1.WebhookClientConfig, p *field.Path) field.ErrorList {
	switch {
	case (cc.URL == nil) == (cc.Service == nil):
		return field.ErrorList{field.Required(p, "exactly one of url or service is required")}
	case cc.URL != nil:
		return validateWebhookURL(*cc.URL, p.Child("url"))
	}
	var errs field.ErrorList
	sp := p.Child("service")
	if cc.Service.Name == "" {
		errs = append(errs, field.Required(sp.Child("name"), "service name is required"))
	}
	if cc.Service.Namespace == "" {
		errs = append(errs, field.Required(sp.Child("namespace"), "service namespace is required"))
	}
	if port := cc.Service.Port; port != nil && (*port < 1 || *port > 65535) {
		errs = append(errs, field.Invalid(sp.Child("port"), *port, "port is not valid: must be between 1 and 65535, inclusive"))
	}
	if cc.Service.Path != nil {
		errs = append(errs, validateWebhookPath(*cc.Service.Path, sp.Child("path"))...)
	}
	return errs
}

// validateWebhookURL: https, a host, no user, query or fragment.
func validateWebhookURL(raw string, p *field.Path) field.ErrorList {
	u, err := url.Parse(raw)
	if err != nil {
		return field.ErrorList{field.Invalid(p, raw, "url must be a valid URL: "+err.Error())}
	}
	var errs field.ErrorList
	if u.Scheme != "https" {
		errs = append(errs, field.Invalid(p, u.Scheme, "'https' is the only allowed URL scheme"))
	}
	if u.Host == "" {
		errs = append(errs, field.Invalid(p, u.Host, "host must be specified"))
	}
	if u.User != nil {
		errs = append(errs, field.Invalid(p, u.User.String(), "user information is not permitted in the URL"))
	}
	if u.Fragment != "" || u.RawQuery != "" {
		errs = append(errs, field.Invalid(p, raw, "fragments and query parameters are not permitted in the URL"))
	}
	return errs
}

func validateWebhookPath(path string, p *field.Path) field.ErrorList {
	if path == "" { // as "/", in Kubernetes
		return nil
	}
	if !strings.HasPrefix(path, "/") {
		return field.ErrorList{field.Invalid(p, path, "must start with a '/'")}
	}
	if path == "/" {
		return nil
	}
	if strings.Contains(path, "//") {
		return field.ErrorList{field.Invalid(p, path, "segment[0] may not be empty")}
	}
	for _, seg := range strings.Split(path[1:], "/") {
		if seg == "." || seg == ".." {
			return field.ErrorList{field.Invalid(p, path, "segments may not be '.' or '..'")}
		}
	}
	return nil
}

func validateMatchConditions(conds []admissionregistrationv1.MatchCondition, p *field.Path) field.ErrorList {
	var errs field.ErrorList
	if len(conds) > webhookMaxMatchConditions {
		errs = append(errs, field.TooMany(p, len(conds), webhookMaxMatchConditions))
	}
	names := sets.New[string]()
	for i, c := range conds {
		cp := p.Index(i)
		if c.Name == "" {
			errs = append(errs, field.Required(cp.Child("name"), ""))
		} else {
			for _, msg := range validation.IsQualifiedName(c.Name) {
				errs = append(errs, field.Invalid(cp.Child("name"), c.Name, msg))
			}
			if names.Has(c.Name) {
				errs = append(errs, field.Duplicate(cp.Child("name"), c.Name))
			}
			names.Insert(c.Name)
		}
		if c.Expression == "" {
			errs = append(errs, field.Required(cp.Child("expression"), ""))
			continue
		}
		res := celplugin.NewCompiler(webhookCELEnv()).CompileCELExpression(
			&matchconditions.MatchCondition{Name: c.Name, Expression: c.Expression},
			celplugin.OptionalVariableDeclarations{HasAuthorizer: true}, environment.NewExpressions)
		if res.Error != nil {
			errs = append(errs, field.Invalid(cp.Child("expression"), c.Expression, res.Error.Detail))
		}
	}
	return errs
}
