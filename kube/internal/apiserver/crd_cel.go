package apiserver

import (
	"fmt"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"

	celgo "github.com/google/cel-go/cel"
	apiextensionsinternal "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	schemacel "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel/model"
	"k8s.io/apimachinery/pkg/util/validation/field"
	celconfig "k8s.io/apiserver/pkg/apis/cel"
	apiservercel "k8s.io/apiserver/pkg/cel"
	"k8s.io/apiserver/pkg/cel/environment"
)

// The CEL cost limits of Kubernetes' CRD validation: per expression, and
// for all of a version's schema.
const (
	celExpressionCostLimit = 10000000
	celCRDCostLimit        = 100000000
)

// This file checks a CRD's x-kubernetes-validations as Kubernetes does,
// compiling them with apiextensions-apiserver's own CEL package. It walks
// the schema itself rather than calling Kubernetes' whole CRD validation,
// which would link the apiserver's webhook and egress code (grpc,
// OpenTelemetry) for nothing.

// celEnvSet is Kubernetes' base CEL environment, made once.
var celEnvSet = sync.OnceValue(func() *environment.EnvSet {
	return environment.MustBaseEnvSet(environment.DefaultCompatibilityVersion())
})

// validateCRDRules checks the rules of every version's schema; old is
// the stored CRD on update, whose expressions keep compiling in the
// stored-expressions environment, and whose unchanged versions are not
// refused for their cost.
func validateCRDRules(crd, old *apiextensionsv1.CustomResourceDefinition) field.ErrorList {
	if crd == nil {
		return nil
	}
	loader := preexisting{rules: map[string]bool{}, messages: map[string]bool{}}
	if old != nil {
		for _, v := range old.Spec.Versions {
			if ss := structuralOf(v.Schema); ss != nil {
				loader.collect(ss)
			}
		}
	}
	var errs field.ErrorList
	for i, v := range crd.Spec.Versions {
		ss := structuralOf(v.Schema)
		if ss == nil {
			continue // no schema, or not structural: validateCRDVersion says why
		}
		w := ruleWalker{loader: loader, suppress: unchangedVersion(v, old), total: &ruleCosts{}}
		sp := field.NewPath("spec", "versions").Index(i).Child("schema", "openAPIV3Schema")
		one := uint64(1)
		w.walk(ss, sp, &one, nil, true)
		errs = append(errs, w.errs...)
		if w.total.sum > celCRDCostLimit {
			for _, e := range w.total.top {
				errs = append(errs, field.Forbidden(e.path, "contributed to estimated rule cost total exceeding cost limit for entire OpenAPIv3 schema"))
			}
			errs = append(errs, field.Forbidden(sp, costMessage("x-kubernetes-validations estimated rule cost total for entire OpenAPIv3 schema", w.total.sum, celCRDCostLimit)))
		}
	}
	return errs
}

// structuralOf is a version's schema as a valid structural schema; nil
// if it has none or isn't one.
func structuralOf(v *apiextensionsv1.CustomResourceValidation) *structuralschema.Structural {
	if v == nil || v.OpenAPIV3Schema == nil {
		return nil
	}
	internal := &apiextensionsinternal.JSONSchemaProps{}
	if err := apiextensionsv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(v.OpenAPIV3Schema, internal, nil); err != nil {
		return nil
	}
	ss, err := structuralschema.NewStructural(internal)
	if err != nil || len(structuralschema.ValidateStructural(nil, ss)) > 0 {
		return nil
	}
	return ss
}

// unchangedVersion is whether old has version v with the same schema.
func unchangedVersion(v apiextensionsv1.CustomResourceDefinitionVersion, old *apiextensionsv1.CustomResourceDefinition) bool {
	if old == nil {
		return false
	}
	i := slices.IndexFunc(old.Spec.Versions, func(o apiextensionsv1.CustomResourceDefinitionVersion) bool { return o.Name == v.Name })
	return i >= 0 && reflect.DeepEqual(old.Spec.Versions[i].Schema, v.Schema)
}

// preexisting is the expressions the stored CRD already has: they
// compile in the stored-expressions environment, so that a CRD stays
// writable across a change of the environment.
type preexisting struct{ rules, messages map[string]bool }

func (p preexisting) collect(ss *structuralschema.Structural) {
	for _, r := range ss.XValidations {
		p.rules[r.Rule] = true
		if r.MessageExpression != "" {
			p.messages[r.MessageExpression] = true
		}
	}
	for _, c := range children(ss) {
		p.collect(c.schema)
	}
}

func (p preexisting) RuleEnv(es *environment.EnvSet, expr string) *celgo.Env {
	if p.rules[expr] {
		return es.StoredExpressionsEnv()
	}
	return es.NewExpressionsEnv()
}

func (p preexisting) MessageExpressionEnv(es *environment.EnvSet, expr string) *celgo.Env {
	if p.messages[expr] {
		return es.StoredExpressionsEnv()
	}
	return es.NewExpressionsEnv()
}

// child is a schema's sub-schema and how it is reached.
type child struct {
	schema *structuralschema.Structural
	path   func(*field.Path) *field.Path
	// uncorrelated: old and new values can't be paired below here, so
	// transition rules (oldSelf) can't be used
	uncorrelated bool
}

func children(ss *structuralschema.Structural) []child {
	var out []child
	if ap := ss.AdditionalProperties; ap != nil && ap.Structural != nil {
		out = append(out, child{schema: ap.Structural, path: func(p *field.Path) *field.Path { return p.Child("additionalProperties") }})
	}
	names := make([]string, 0, len(ss.Properties))
	for n := range ss.Properties {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		prop := ss.Properties[n]
		out = append(out, child{schema: &prop, uncorrelated: !schemacel.MapIsCorrelatable(ss.XMapType),
			path: func(p *field.Path) *field.Path { return p.Child("properties").Key(n) }})
	}
	if ss.Items != nil {
		out = append(out, child{schema: ss.Items, uncorrelated: ss.XListType == nil || *ss.XListType != "map",
			path: func(p *field.Path) *field.Path { return p.Child("items") }})
	}
	return out
}

// ruleWalker checks the rules of one version's schema.
type ruleWalker struct {
	loader   preexisting
	suppress bool // the version is unchanged: no per-expression cost limit
	total    *ruleCosts
	errs     field.ErrorList
}

// walk checks ss's rules and its children's; card is how many times ss
// can occur in an object (nil: unbounded), noOldSelf where transition
// rules stop being possible (nil: they are).
func (w *ruleWalker) walk(ss *structuralschema.Structural, p *field.Path, card *uint64, noOldSelf *field.Path, root bool) {
	if len(ss.XValidations) > 0 {
		if entryErrs := checkRuleEntries(ss, p); len(entryErrs) > 0 {
			w.errs = append(w.errs, entryErrs...)
		} else {
			w.compile(ss, p, card, noOldSelf, root)
		}
	}
	var childCard *uint64
	if n := maxElements(ss); card != nil && n != nil {
		c := mulGuard(*card, *n)
		childCard = &c
	}
	for _, c := range children(ss) {
		forbid := noOldSelf
		if forbid == nil && c.uncorrelated {
			forbid = p
		}
		w.walk(c.schema, c.path(p), childCard, forbid, false)
	}
}

// compile compiles ss's rules, refusing those that don't compile or cost
// too much.
func (w *ruleWalker) compile(ss *structuralschema.Structural, p *field.Path, card *uint64, noOldSelf *field.Path, root bool) {
	vp := p.Child("x-kubernetes-validations")
	decl := model.SchemaDeclType(ss, root || ss.XEmbeddedResource)
	if decl == nil {
		w.errs = append(w.errs, field.InternalError(vp, fmt.Errorf("internal error: failed to retrieve type information for x-kubernetes-validations")))
		return
	}
	results, err := schemacel.Compile(ss, decl, celconfig.PerCallLimit, celEnvSet(), w.loader)
	if err != nil {
		w.errs = append(w.errs, field.InternalError(vp, err))
		return
	}
	for i, cr := range results {
		w.result(vp.Index(i), ss.XValidations[i], cr, card, noOldSelf)
	}
}

// result reports a compiled rule's errors and adds up its cost.
func (w *ruleWalker) result(rp *field.Path, rule apiextensionsv1.ValidationRule, cr schemacel.CompilationResult, card *uint64, noOldSelf *field.Path) {
	cost := mulGuard(cr.MaxCost, cr.MaxCardinality)
	if card != nil {
		cost = mulGuard(cr.MaxCost, *card)
	}
	if !w.suppress && cost > celExpressionCostLimit {
		w.errs = append(w.errs, field.Forbidden(rp.Child("rule"), costMessage("estimated rule cost", cost, celExpressionCostLimit)))
	}
	w.total.observe(rp.Child("rule"), cost)
	if e := cr.Error; e != nil {
		if e.Type == apiservercel.ErrorTypeRequired {
			w.errs = append(w.errs, field.Required(rp.Child("rule"), e.Detail))
		} else {
			w.errs = append(w.errs, field.Invalid(rp.Child("rule"), rule, e.Detail))
		}
	}
	if e := cr.MessageExpressionError; e != nil {
		w.errs = append(w.errs, field.Invalid(rp.Child("messageExpression"), rule, e.Detail))
	} else if cr.MessageExpression != nil {
		if !w.suppress && cr.MessageExpressionMaxCost > celExpressionCostLimit {
			w.errs = append(w.errs, field.Forbidden(rp.Child("messageExpression"), costMessage("estimated messageExpression cost", cr.MessageExpressionMaxCost, celExpressionCostLimit)))
		}
		w.total.observe(rp.Child("messageExpression"), cr.MessageExpressionMaxCost)
	}
	switch {
	case cr.UsesOldSelf && noOldSelf != nil:
		w.errs = append(w.errs, field.Invalid(rp.Child("rule"), rule.Rule, fmt.Sprintf("oldSelf cannot be used on the uncorrelatable portion of the schema within %v", noOldSelf)))
	case !cr.UsesOldSelf && rule.OptionalOldSelf != nil:
		w.errs = append(w.errs, field.Invalid(rp.Child("optionalOldSelf"), *rule.OptionalOldSelf, "may not be set if oldSelf is not used in rule"))
	}
}

var ruleReasons = []string{"FieldValueDuplicate", "FieldValueForbidden", "FieldValueInvalid", "FieldValueRequired"}

var newlines = regexp.MustCompile(`[\n\r]+`)

// checkRuleEntries checks the rules' fields before they are compiled.
func checkRuleEntries(ss *structuralschema.Structural, p *field.Path) field.ErrorList {
	var errs field.ErrorList
	for i, r := range ss.XValidations {
		rp := p.Child("x-kubernetes-validations").Index(i)
		rule, msg := strings.TrimSpace(r.Rule), strings.TrimSpace(r.Message)
		switch {
		case rule == "":
			errs = append(errs, field.Required(rp.Child("rule"), "rule is not specified"))
		case r.Message != "" && msg == "":
			errs = append(errs, field.Invalid(rp.Child("message"), r.Message, "must be non-empty if specified"))
		case newlines.MatchString(msg):
			errs = append(errs, field.Invalid(rp.Child("message"), r.Message, "must not contain line breaks"))
		case newlines.MatchString(rule) && msg == "":
			errs = append(errs, field.Required(rp.Child("message"), "message must be specified if rule contains line breaks"))
		}
		if r.MessageExpression != "" && strings.TrimSpace(r.MessageExpression) == "" {
			errs = append(errs, field.Required(rp.Child("messageExpression"), "messageExpression must be non-empty if specified"))
		}
		if r.Reason != nil && !slices.Contains(ruleReasons, string(*r.Reason)) {
			errs = append(errs, field.NotSupported(rp.Child("reason"), *r.Reason, ruleReasons))
		}
		errs = append(errs, checkRuleFieldPath(ss, rp.Child("fieldPath"), r.FieldPath)...)
	}
	return errs
}

func checkRuleFieldPath(ss *structuralschema.Structural, p *field.Path, fp string) field.ErrorList {
	switch {
	case fp == "":
		return nil
	case strings.TrimSpace(fp) == "":
		return field.ErrorList{field.Invalid(p, fp, "must be non-empty if specified")}
	case newlines.MatchString(fp):
		return field.ErrorList{field.Invalid(p, fp, "must not contain line breaks")}
	}
	if _, _, err := schemacel.ValidFieldPath(fp, ss); err != nil {
		return field.ErrorList{field.Invalid(p, fp, "must be a valid path")}
	}
	return nil
}

// maxElements is how many children a schema can have: its maxItems or
// maxProperties (nil: unbounded); 1 for an object's fields.
func maxElements(ss *structuralschema.Structural) *uint64 {
	limit := func(n *int64) *uint64 {
		if n == nil {
			return nil
		}
		v := uint64(max(*n, 0))
		return &v
	}
	one := uint64(1)
	vv := ss.ValueValidation
	if vv == nil {
		vv = &structuralschema.ValueValidation{}
	}
	switch {
	case ss.Type == "object" && ss.AdditionalProperties != nil:
		return limit(vv.MaxProperties)
	case ss.Type == "array":
		return limit(vv.MaxItems)
	}
	return &one
}

func mulGuard(a, b uint64) uint64 {
	if a == 0 {
		return 0
	}
	if math.MaxUint64/a < b {
		return math.MaxUint64
	}
	return a * b
}

// costMessage is Kubernetes' message for a cost over its limit.
func costMessage(name string, cost, limit uint64) string {
	f := float64(cost) / float64(limit)
	factor := fmt.Sprintf("%.1fx", f)
	switch {
	case f > 100:
		factor = "more than 100x"
	case f < 1.5:
		factor = fmt.Sprintf("%fx", f)
	}
	return fmt.Sprintf("%s exceeds budget by factor of %s (try simplifying the rule, or adding maxItems, maxProperties, and maxLength where arrays, maps, and strings are declared)", name, factor)
}

// ruleCosts adds up a schema's rule costs, keeping the four most
// expensive (of at least 1% of the limit) to name.
type ruleCosts struct {
	sum uint64
	top []ruleCost
}

type ruleCost struct {
	path *field.Path
	cost uint64
}

func (c *ruleCosts) observe(p *field.Path, cost uint64) {
	c.sum = addGuard(c.sum, cost)
	if cost < celCRDCostLimit/100 {
		return
	}
	c.top = append(c.top, ruleCost{path: p, cost: cost})
	slices.SortStableFunc(c.top, func(a, b ruleCost) int {
		switch {
		case a.cost > b.cost:
			return -1
		case a.cost < b.cost:
			return 1
		}
		return 0
	})
	if len(c.top) > 4 {
		c.top = c.top[:4]
	}
}

func addGuard(a, b uint64) uint64 {
	if math.MaxUint64-a < b {
		return math.MaxUint64
	}
	return a + b
}
