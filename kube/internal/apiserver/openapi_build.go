package apiserver

import (
	"fmt"
	"maps"

	restful "github.com/emicklei/go-restful/v3"
	crdopenapi "k8s.io/apiextensions-apiserver/pkg/controller/openapi/builder"
	"k8s.io/apimachinery/pkg/runtime/schema"
	apiopenapi "k8s.io/apiserver/pkg/endpoints/openapi"
	"k8s.io/klog/v2"
	"k8s.io/kube-openapi/pkg/builder"
	"k8s.io/kube-openapi/pkg/builder3"
	"k8s.io/kube-openapi/pkg/common"
	"k8s.io/kube-openapi/pkg/common/restfuladapter"
	"k8s.io/kube-openapi/pkg/spec3"
	"k8s.io/kube-openapi/pkg/util"
	"k8s.io/kube-openapi/pkg/validation/spec"

	"github.com/asc/sax/kube/internal/openapidefs"
)

const (
	v2RefPrefix  = "#/definitions/"
	v3RefPrefix  = "#/components/schemas/"
	bearerToken  = "BearerToken"
	objectMeta   = "io.k8s.apimachinery.pkg.apis.meta.v1.ObjectMeta"
	listMeta     = "io.k8s.apimachinery.pkg.apis.meta.v1.ListMeta"
	bearerHeader = "authorization"
)

// crdOpenAPIOptions are what apiextensions-apiserver builds CRDs' specs
// with (field selectors are GA).
func crdOpenAPIOptions(v2 bool) crdopenapi.Options {
	return crdopenapi.Options{V2: v2, IncludeSelectableFields: true}
}

// openAPIWebService is the routes of the built-in resources rs.
func openAPIWebService(rs []*resource) *restful.WebService {
	ws := new(restful.WebService)
	for _, r := range rs {
		if r.custom == nil {
			openAPIRoutes(ws, r)
		}
	}
	return ws
}

// withStandIns is defs and a definition for each kind in rs that has
// none (a kind Kubernetes doesn't serve itself, as metrics.k8s.io's) and
// its list, so the builders find every kind they're given.
func withStandIns(defs openapidefs.Definitions, rs []*resource, refPrefix string) map[string]common.OpenAPIDefinition {
	out := make(map[string]common.OpenAPIDefinition, len(defs)+4)
	for k, v := range defs {
		// builder3 deletes an extension from each top-level schema: a
		// copy of its own, as defs are shared
		v.Schema.Extensions = maps.Clone(v.Schema.Extensions)
		out[k] = v
	}
	for _, r := range rs {
		if r.custom != nil {
			continue
		}
		obj := util.GetCanonicalTypeName(sampleFor(r.gvk))
		if !hasDef(out, obj) {
			out[obj] = standIn(r.gvk, refPrefix)
		}
		listGVK := r.gvk.GroupVersion().WithKind(r.gvk.Kind + "List")
		if list := util.GetCanonicalTypeName(sampleFor(listGVK)); !hasDef(out, list) {
			out[list] = standInList(listGVK, obj, refPrefix)
		}
	}
	return out
}

func hasDef(defs map[string]common.OpenAPIDefinition, name string) bool {
	_, ok := defs[name]
	return ok
}

// standIn is a kind's definition with only what every object has.
func standIn(gvk schema.GroupVersionKind, refPrefix string) common.OpenAPIDefinition {
	s := typeMeta(gvk, gvk.Kind+" is served by sax k without a published schema.")
	s.SetProperty("metadata", *spec.RefSchema(refPrefix + objectMeta).WithDescription("Standard object's metadata."))
	return common.OpenAPIDefinition{Schema: *s, Dependencies: []string{objectMeta}}
}

// standInList is a list kind's definition, of items of item.
func standInList(gvk schema.GroupVersionKind, item, refPrefix string) common.OpenAPIDefinition {
	s := typeMeta(gvk, gvk.Kind+" is a list of "+gvk.Kind[:len(gvk.Kind)-len("List")]+".").WithRequired("items")
	s.SetProperty("items", *spec.ArrayProperty(spec.RefSchema(refPrefix + item)).WithDescription("List of items."))
	s.SetProperty("metadata", *spec.RefSchema(refPrefix + listMeta).WithDescription("Standard list metadata."))
	return common.OpenAPIDefinition{Schema: *s, Dependencies: []string{item, listMeta}}
}

func typeMeta(gvk schema.GroupVersionKind, desc string) *spec.Schema {
	s := new(spec.Schema).Typed("object", "").WithDescription(desc)
	s.SetProperty("apiVersion", *spec.StringProperty().WithDescription("APIVersion defines the versioned schema of this representation of an object."))
	s.SetProperty("kind", *spec.StringProperty().WithDescription("Kind is a string value representing the REST resource this object represents."))
	s.AddExtension("x-kubernetes-group-version-kind", []any{map[string]any{"group": gvk.Group, "version": gvk.Version, "kind": gvk.Kind}})
	return s
}

// buildOpenAPIV2 is /openapi/v2: every resource rs serves, built-in
// ones from Kubernetes' definitions, CRDs' as apiextensions-apiserver
// builds them, merged as it merges them.
func buildOpenAPIV2(rs []*resource, version string) (*spec.Swagger, error) {
	defs, err := openapidefs.V2()
	if err != nil {
		return nil, err
	}
	all := withStandIns(defs, rs, v2RefPrefix)
	cfg := &common.Config{
		ProtocolList:          []string{"https"},
		Info:                  &spec.Info{InfoProps: spec.InfoProps{Title: "Kubernetes", Version: version}},
		CommonResponses:       map[int]spec.Response{401: {ResponseProps: spec.ResponseProps{Description: "Unauthorized"}}},
		GetOperationIDAndTags: apiopenapi.GetOperationIDAndTags,
		GetDefinitionName:     func(name string) (string, spec.Extensions) { return name, nil },
		GetDefinitions:        func(common.ReferenceCallback) map[string]common.OpenAPIDefinition { return all },
		SecurityDefinitions: &spec.SecurityDefinitions{bearerToken: &spec.SecurityScheme{SecuritySchemeProps: spec.SecuritySchemeProps{
			Type: "apiKey", Name: bearerHeader, In: "header", Description: "Bearer Token authentication"}}},
		DefaultSecurity: []map[string][]string{{bearerToken: {}}},
	}
	static, err := builder.BuildOpenAPISpecFromRoutes(restfuladapter.AdaptWebServices([]*restful.WebService{openAPIWebService(rs)}), cfg)
	if err != nil {
		return nil, fmt.Errorf("openapi v2: %w", err)
	}
	var crds []*spec.Swagger
	for _, r := range rs {
		if r.custom == nil || r.custom.def == nil {
			continue
		}
		sw, err := crdopenapi.BuildOpenAPIV2(r.custom.def, r.gvk.Version, crdOpenAPIOptions(true))
		if err != nil { // as apiextensions-apiserver, serve the others
			klog.Errorf("openapi v2 for %s %s: %v", r.custom.crd, r.gvk.Version, err)
			continue
		}
		crds = append(crds, sw)
	}
	return crdopenapi.MergeSpecs(static, crds...)
}

// buildOpenAPIV3 is the /openapi/v3 document of group version gv, whose
// resources are rs.
func buildOpenAPIV3(gv schema.GroupVersion, rs []*resource, version string) (*spec3.OpenAPI, error) {
	var builtin []*resource
	var crds []*spec3.OpenAPI
	for _, r := range rs {
		if r.gvk.GroupVersion() != gv {
			continue
		}
		if r.custom == nil {
			builtin = append(builtin, r)
			continue
		}
		if r.custom.def == nil {
			continue
		}
		doc, err := crdopenapi.BuildOpenAPIV3(r.custom.def, gv.Version, crdOpenAPIOptions(false))
		if err != nil {
			klog.Errorf("openapi v3 for %s %s: %v", r.custom.crd, gv.Version, err)
			continue
		}
		crds = append(crds, doc)
	}
	var doc *spec3.OpenAPI
	var err error
	if len(builtin) > 0 || len(crds) == 0 {
		doc, err = buildBuiltinV3(builtin, version)
	} else {
		doc, err = crdopenapi.MergeSpecsV3(crds...)
	}
	if err != nil {
		return nil, fmt.Errorf("openapi v3 %s: %w", gv, err)
	}
	doc.Info = &spec.Info{InfoProps: spec.InfoProps{Title: "Kubernetes", Version: version}}
	if doc.Components == nil {
		doc.Components = &spec3.Components{}
	}
	doc.Components.SecuritySchemes = spec3.SecuritySchemes{bearerToken: &spec3.SecurityScheme{SecuritySchemeProps: spec3.SecuritySchemeProps{
		Type: "apiKey", Name: bearerHeader, In: "header", Description: "Bearer Token authentication"}}}
	return doc, nil
}

func buildBuiltinV3(rs []*resource, version string) (*spec3.OpenAPI, error) {
	defs, err := openapidefs.V3()
	if err != nil {
		return nil, err
	}
	all := withStandIns(defs, rs, v3RefPrefix)
	cfg := &common.OpenAPIV3Config{
		Info:                  &spec.Info{InfoProps: spec.InfoProps{Title: "Kubernetes", Version: version}},
		CommonResponses:       map[int]*spec3.Response{401: {ResponseProps: spec3.ResponseProps{Description: "Unauthorized"}}},
		GetOperationIDAndTags: apiopenapi.GetOperationIDAndTags,
		GetDefinitionName:     func(name string) (string, spec.Extensions) { return name, nil },
		GetDefinitions:        func(common.ReferenceCallback) map[string]common.OpenAPIDefinition { return all },
	}
	return builder3.BuildOpenAPISpecFromRoutes(restfuladapter.AdaptWebServices([]*restful.WebService{openAPIWebService(rs)}), cfg)
}
