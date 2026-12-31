package apiserver

import (
	"context"
	"slices"
	"strings"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/defaulting"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/client-go/util/jsonpath"
)

// validateCRD checks a CRD: its name, group, names and scope, its
// versions, and each version's schema (which must be structural), printer
// columns and subresources; on update, what may not change.
func validateCRD(obj, old runtime.Object) field.ErrorList {
	crd := obj.(*apiextensionsv1.CustomResourceDefinition)
	spec := field.NewPath("spec")
	var errs field.ErrorList
	if want := crd.Spec.Names.Plural + "." + crd.Spec.Group; crd.Name != want {
		errs = append(errs, field.Invalid(field.NewPath("metadata", "name"), crd.Name, "must be spec.names.plural+\".\"+spec.group: "+want))
	}
	if msgs := validation.IsDNS1123Subdomain(crd.Spec.Group); len(msgs) > 0 || !strings.Contains(crd.Spec.Group, ".") {
		errs = append(errs, field.Invalid(spec.Child("group"), crd.Spec.Group, "should be a domain with at least one dot"))
	}
	errs = append(errs, validateCRDNames(crd.Spec.Names, spec.Child("names"))...)
	switch crd.Spec.Scope {
	case apiextensionsv1.NamespaceScoped, apiextensionsv1.ClusterScoped:
	default:
		errs = append(errs, field.NotSupported(spec.Child("scope"), crd.Spec.Scope, []string{"Cluster", "Namespaced"}))
	}
	if c := crd.Spec.Conversion; c != nil && c.Strategy != apiextensionsv1.NoneConverter && c.Strategy != apiextensionsv1.WebhookConverter {
		errs = append(errs, field.NotSupported(spec.Child("conversion", "strategy"), c.Strategy, []string{"None", "Webhook"}))
	}
	errs = append(errs, validateCRDVersions(crd.Spec.Versions, spec.Child("versions"))...)
	o, _ := old.(*apiextensionsv1.CustomResourceDefinition)
	errs = append(errs, validateCRDRules(crd, o)...)
	if o != nil {
		errs = append(errs, validateCRDUpdate(crd, o)...)
	}
	return errs
}

func validateCRDNames(n apiextensionsv1.CustomResourceDefinitionNames, p *field.Path) field.ErrorList {
	var errs field.ErrorList
	label := func(path *field.Path, v string, lower bool) {
		check := v
		if !lower {
			check = strings.ToLower(v)
		}
		if v == "" {
			errs = append(errs, field.Required(path, ""))
		} else if msgs := validation.IsDNS1035Label(check); len(msgs) > 0 || (lower && v != strings.ToLower(v)) {
			errs = append(errs, field.Invalid(path, v, "must be a lowercase DNS-1035 label"))
		}
	}
	label(p.Child("plural"), n.Plural, true)
	label(p.Child("singular"), n.Singular, true)
	label(p.Child("kind"), n.Kind, false)
	label(p.Child("listKind"), n.ListKind, false)
	if n.Kind != "" && n.Kind == n.ListKind {
		errs = append(errs, field.Invalid(p.Child("listKind"), n.ListKind, "must not be the same as kind"))
	}
	for i, s := range n.ShortNames {
		label(p.Child("shortNames").Index(i), s, true)
	}
	for i, c := range n.Categories {
		label(p.Child("categories").Index(i), c, true)
	}
	return errs
}

func validateCRDVersions(vs []apiextensionsv1.CustomResourceDefinitionVersion, p *field.Path) field.ErrorList {
	var errs field.ErrorList
	if len(vs) == 0 {
		return field.ErrorList{field.Required(p, "at least one version")}
	}
	storage, served := 0, 0
	seen := map[string]bool{}
	for i, v := range vs {
		vp := p.Index(i)
		if msgs := validation.IsDNS1035Label(v.Name); len(msgs) > 0 {
			errs = append(errs, field.Invalid(vp.Child("name"), v.Name, strings.Join(msgs, "; ")))
		}
		if seen[v.Name] {
			errs = append(errs, field.Duplicate(vp.Child("name"), v.Name))
		}
		seen[v.Name] = true
		if v.Storage {
			storage++
		}
		if v.Served {
			served++
		}
		errs = append(errs, validateCRDVersion(v, vp)...)
	}
	if storage != 1 {
		errs = append(errs, field.Invalid(p, storage, "exactly one version must be the storage version"))
	}
	if served == 0 {
		errs = append(errs, field.Invalid(p, served, "at least one version must be served"))
	}
	return errs
}

// validateCRDVersion checks a version's schema, columns and subresources.
func validateCRDVersion(v apiextensionsv1.CustomResourceDefinitionVersion, p *field.Path) field.ErrorList {
	var errs field.ErrorList
	sp := p.Child("schema", "openAPIV3Schema")
	if v.Schema == nil || v.Schema.OpenAPIV3Schema == nil {
		errs = append(errs, field.Required(sp, "schemas are required"))
	} else if sch, err := compileSchema(v.Schema); err != nil {
		errs = append(errs, field.Invalid(sp, "", err.Error()))
	} else {
		errs = append(errs, validateStructural(sch.structural, sp)...)
	}
	for i, c := range v.AdditionalPrinterColumns {
		cp := p.Child("additionalPrinterColumns").Index(i)
		if !slices.Contains([]string{"integer", "number", "string", "boolean", "date"}, c.Type) {
			errs = append(errs, field.NotSupported(cp.Child("type"), c.Type, []string{"boolean", "date", "integer", "number", "string"}))
		}
		if c.Name == "" {
			errs = append(errs, field.Required(cp.Child("name"), ""))
		}
		if err := jsonpath.New(c.Name).Parse("{" + c.JSONPath + "}"); err != nil || c.JSONPath == "" {
			errs = append(errs, field.Invalid(cp.Child("jsonPath"), c.JSONPath, "must be a simple JSON path"))
		}
	}
	if sub := v.Subresources; sub != nil && sub.Scale != nil {
		sc, scp := sub.Scale, p.Child("subresources", "scale")
		if !simplePath(sc.SpecReplicasPath, ".spec.") {
			errs = append(errs, field.Invalid(scp.Child("specReplicasPath"), sc.SpecReplicasPath, "should be a json path under .spec"))
		}
		if !simplePath(sc.StatusReplicasPath, ".status.") {
			errs = append(errs, field.Invalid(scp.Child("statusReplicasPath"), sc.StatusReplicasPath, "should be a json path under .status"))
		}
		if l := sc.LabelSelectorPath; l != nil && !simplePath(*l, ".spec.") && !simplePath(*l, ".status.") {
			errs = append(errs, field.Invalid(scp.Child("labelSelectorPath"), *l, "should be a json path under either .spec or .status"))
		}
	}
	return errs
}

// validateStructural checks that a schema is structural, and that its
// defaults validate and are pruned.
func validateStructural(ss *structuralschema.Structural, p *field.Path) field.ErrorList {
	errs := structuralschema.ValidateStructural(p, ss)
	if len(errs) > 0 {
		return errs
	}
	derrs, err := defaulting.ValidateDefaults(context.Background(), p, ss, true, true)
	if err != nil {
		return append(errs, field.InternalError(p, err))
	}
	return derrs
}

// simplePath is whether p is a dotted path under prefix (.spec.replicas).
func simplePath(p, prefix string) bool {
	rest, ok := strings.CutPrefix(p, prefix)
	if !ok || rest == "" {
		return false
	}
	for _, part := range strings.Split(rest, ".") {
		if part == "" || strings.ContainsAny(part, "[]*") {
			return false
		}
	}
	return true
}

// validateCRDUpdate checks what may not change: the group and the scope,
// and versions objects may still be stored at.
func validateCRDUpdate(crd, old *apiextensionsv1.CustomResourceDefinition) field.ErrorList {
	var errs field.ErrorList
	spec := field.NewPath("spec")
	if crd.Spec.Group != old.Spec.Group {
		errs = append(errs, field.Invalid(spec.Child("group"), crd.Spec.Group, "field is immutable"))
	}
	if crd.Spec.Scope != old.Spec.Scope {
		errs = append(errs, field.Invalid(spec.Child("scope"), crd.Spec.Scope, "field is immutable"))
	}
	for _, sv := range crd.Status.StoredVersions {
		if !slices.ContainsFunc(crd.Spec.Versions, func(v apiextensionsv1.CustomResourceDefinitionVersion) bool { return v.Name == sv }) {
			errs = append(errs, field.Invalid(spec.Child("versions"), sv, "must have exactly one version marked as storage version; status.storedVersions["+sv+"] is not in spec.versions"))
		}
	}
	return errs
}
