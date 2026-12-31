package apiserver

import (
	"fmt"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// crdResources is what an established CRD serves: a resource for each
// served version, the stored one first, under the names it was accepted
// with. None for a CRD not established (its names were refused).
func crdResources(crd *apiextensionsv1.CustomResourceDefinition) ([]*resource, error) {
	if !crdCondition(crd, apiextensionsv1.Established) {
		return nil, nil
	}
	storage := storageVersion(crd)
	// a schema apply can't read still serves, its objects merged as
	// deduced (lists atomic)
	types, _ := crdTypeConverter(crd, crd.Status.AcceptedNames.Kind)
	var rs []*resource
	for _, v := range crd.Spec.Versions {
		if !v.Served {
			continue
		}
		r, err := versionResource(crd, v, storage)
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", crd.Name, v.Name, err)
		}
		if types != nil {
			r.custom.types = types
		}
		if v.Name == storage {
			rs = append([]*resource{r}, rs...)
		} else {
			rs = append(rs, r)
		}
	}
	return rs, nil
}

// storageVersion is the version a CRD's objects are stored at.
func storageVersion(crd *apiextensionsv1.CustomResourceDefinition) string {
	for _, v := range crd.Spec.Versions {
		if v.Storage {
			return v.Name
		}
	}
	return ""
}

func crdCondition(crd *apiextensionsv1.CustomResourceDefinition, typ apiextensionsv1.CustomResourceDefinitionConditionType) bool {
	for _, c := range crd.Status.Conditions {
		if c.Type == typ {
			return c.Status == apiextensionsv1.ConditionTrue
		}
	}
	return false
}

// versionResource is one served version of a CRD.
func versionResource(crd *apiextensionsv1.CustomResourceDefinition, v apiextensionsv1.CustomResourceDefinitionVersion, storage string) (*resource, error) {
	sch, err := compileSchema(v.Schema)
	if err != nil {
		return nil, err
	}
	names := crd.Status.AcceptedNames
	gvk := schema.GroupVersionKind{Group: crd.Spec.Group, Version: v.Name, Kind: names.Kind}
	ck := &customKind{crd: crd.Name, storage: storage, schema: sch, terminating: crd.DeletionTimestamp != nil,
		webhook: crd.Spec.Conversion != nil && crd.Spec.Conversion.Strategy == apiextensionsv1.WebhookConverter}
	if v.Schema != nil && v.Schema.OpenAPIV3Schema != nil {
		ck.openAPI = openAPISchema(gvk, v.Schema.OpenAPIV3Schema)
	}
	r := &resource{
		gvk: gvk, plural: names.Plural, singular: names.Singular, shortNames: names.ShortNames, categories: names.Categories,
		namespaced: crd.Spec.Scope == apiextensionsv1.NamespaceScoped,
		newObj:     newUnstructured, validName: apivalidation.NameIsDNSSubdomain,
		prepare:  func(runtime.Object, runtime.Object) {},
		validate: ck.validate,
		hasSpec:  true,
		custom:   ck, noAge: true,
	}
	if err := setColumns(r, v.AdditionalPrinterColumns); err != nil {
		return nil, err
	}
	if sub := v.Subresources; sub != nil {
		r.status = sub.Status != nil
		if sub.Scale != nil {
			r.scale = customScaler(sub.Scale)
		}
	}
	r.fields = selectableFields(v.SelectableFields)
	return r, nil
}
