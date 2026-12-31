package apiserver

import (
	"fmt"
	"reflect"
	"strings"
	"sync"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/managedfields"
	"k8s.io/client-go/applyconfigurations"
	"k8s.io/kube-openapi/pkg/schemaconv"
	"k8s.io/kube-openapi/pkg/util"
	"k8s.io/kube-openapi/pkg/validation/spec"
	smdschema "sigs.k8s.io/structured-merge-diff/v6/schema"
	"sigs.k8s.io/structured-merge-diff/v6/typed"
)

// metaPrefix is the OpenAPI names of meta/v1's types (ObjectMeta and
// what it uses), which a CRD's schema refers to for metadata.
const metaPrefix = "io.k8s.apimachinery.pkg.apis.meta.v1."

// builtinTypes is the structured-merge-diff schema of every k8s.io/api
// type: the one client-go generates from Kubernetes' OpenAPI. client-go
// keeps its parser internal, so it is read off a converted object.
var builtinTypes = sync.OnceValues(func() (*typed.Parser, error) {
	sch := runtime.NewScheme()
	if err := corev1.AddToScheme(sch); err != nil {
		return nil, err
	}
	tv, err := applyconfigurations.NewTypeConverter(sch).ObjectToTyped(
		&corev1.ConfigMap{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"}})
	if err != nil {
		return nil, fmt.Errorf("the built-in types' schema: %w", err)
	}
	return &typed.Parser{Schema: smdschema.Schema{Types: tv.Schema().Types}}, nil
})

// kindTypes converts the objects of one kind, in each of its versions,
// to and from structured-merge-diff's typed values.
type kindTypes struct {
	types map[schema.GroupVersionKind]*typed.ParseableType
	// def is the kind an object without one is
	def schema.GroupVersionKind
}

func (k *kindTypes) ObjectToTyped(obj runtime.Object, opts ...typed.ValidationOptions) (*typed.TypedValue, error) {
	gvk := obj.GetObjectKind().GroupVersionKind()
	if gvk.Empty() {
		gvk = k.def
	}
	t := k.types[gvk]
	if t == nil {
		return nil, runtime.NewNotRegisteredErrForKind("sax-k", gvk)
	}
	if u, ok := obj.(*unstructured.Unstructured); ok {
		return t.FromUnstructured(u.Object, opts...)
	}
	return t.FromStructured(obj, opts...)
}

func (k *kindTypes) TypedToObject(v *typed.TypedValue) (runtime.Object, error) {
	m, ok := v.AsValue().Unstructured().(map[string]any)
	if !ok {
		return nil, fmt.Errorf("the typed value is a %T, not an object", v.AsValue().Unstructured())
	}
	return &unstructured.Unstructured{Object: m}, nil
}

// builtinTypeConverter is a built-in kind's converter, by its Go type;
// the deduced one for a type the schema doesn't have.
func builtinTypeConverter(r *resource) managedfields.TypeConverter {
	p, err := builtinTypes()
	if err != nil {
		return managedfields.NewDeducedTypeConverter()
	}
	rt := reflect.TypeOf(r.newObj()).Elem()
	name := util.ToRESTFriendlyName(rt.PkgPath() + "." + rt.Name())
	if _, ok := p.Schema.FindNamedType(name); !ok {
		return managedfields.NewDeducedTypeConverter()
	}
	return &kindTypes{types: map[schema.GroupVersionKind]*typed.ParseableType{r.gvk: ptr(p.Type(name))}, def: r.gvk}
}

func ptr[T any](v T) *T { return &v }

// crdTypeConverter is a CRD's converter for all its served versions,
// from their structural schemas, with metadata as ObjectMeta (as
// Kubernetes builds it); the deduced one when a version has no schema.
func crdTypeConverter(crd *apiextensionsv1.CustomResourceDefinition, kind string) (managedfields.TypeConverter, error) {
	models := map[string]*spec.Schema{}
	var gvks []schema.GroupVersionKind
	for _, v := range crd.Spec.Versions {
		if !v.Served {
			continue
		}
		sch, err := compileSchema(v.Schema)
		if err != nil {
			return nil, err
		}
		if sch == nil {
			return managedfields.NewDeducedTypeConverter(), nil
		}
		gvk := schema.GroupVersionKind{Group: crd.Spec.Group, Version: v.Name, Kind: kind}
		s := sch.structural.ToKubeOpenAPI()
		withObjectMeta(s)
		models[openAPIName(gvk)] = s
		gvks = append(gvks, gvk)
	}
	return modelsConverter(models, gvks)
}

// modelsConverter converts gvks by OpenAPI models named as openAPIName
// names them, with meta/v1's types from the built-in schema.
func modelsConverter(models map[string]*spec.Schema, gvks []schema.GroupVersionKind) (managedfields.TypeConverter, error) {
	out, err := schemaconv.ToSchemaFromOpenAPI(models, false)
	if err != nil {
		return nil, fmt.Errorf("the schema for apply: %w", err)
	}
	types := out.Types
	have := map[string]bool{}
	for _, t := range types {
		have[t.Name] = true
	}
	b, err := builtinTypes()
	if err != nil {
		return nil, err
	}
	for _, t := range b.Schema.Types {
		if strings.HasPrefix(t.Name, metaPrefix) && !have[t.Name] {
			types = append(types, t)
		}
	}
	p := &typed.Parser{Schema: smdschema.Schema{Types: types}}
	k := &kindTypes{types: map[schema.GroupVersionKind]*typed.ParseableType{}}
	for _, gvk := range gvks {
		k.types[gvk] = ptr(p.Type(openAPIName(gvk)))
	}
	if len(gvks) > 0 {
		k.def = gvks[0]
	}
	return k, nil
}

// withObjectMeta makes s, an object's schema, have apiVersion, kind and
// metadata as every object does, here and in the resources it embeds;
// and drops nullable, as Kubernetes does for apply.
func withObjectMeta(s *spec.Schema) {
	walkSchema(s, func(n *spec.Schema) {
		n.Nullable = false
		if embedded, _ := n.Extensions.GetBool("x-kubernetes-embedded-resource"); embedded {
			setObjectMeta(n)
		}
	})
	setObjectMeta(s)
}

func setObjectMeta(s *spec.Schema) {
	if s.Properties == nil {
		s.Properties = map[string]spec.Schema{}
	}
	s.Properties["apiVersion"] = *spec.StringProperty()
	s.Properties["kind"] = *spec.StringProperty()
	s.Properties["metadata"] = *spec.RefSchema("#/definitions/" + metaPrefix + "ObjectMeta")
}

// walkSchema calls f on s and every schema under it.
func walkSchema(s *spec.Schema, f func(*spec.Schema)) {
	f(s)
	for k, p := range s.Properties {
		walkSchema(&p, f)
		s.Properties[k] = p
	}
	if s.Items != nil && s.Items.Schema != nil {
		walkSchema(s.Items.Schema, f)
	}
	if s.AdditionalProperties != nil && s.AdditionalProperties.Schema != nil {
		walkSchema(s.AdditionalProperties.Schema, f)
	}
}

// pruneTyped drops from v the fields that type tr doesn't have, so an
// apply of a built-in kind reports them as fieldValidation says instead
// of failing on them.
func pruneTyped(v any, s *smdschema.Schema, tr smdschema.TypeRef) {
	atom, ok := s.Resolve(tr)
	if !ok {
		return
	}
	switch x := v.(type) {
	case map[string]any:
		if atom.Map == nil {
			return
		}
		for k, val := range x {
			if f, ok := atom.Map.FindField(k); ok {
				pruneTyped(val, s, f.Type)
			} else if atom.Map.ElementType != (smdschema.TypeRef{}) {
				pruneTyped(val, s, atom.Map.ElementType)
			} else {
				delete(x, k)
			}
		}
	case []any:
		if atom.List == nil {
			return
		}
		for _, item := range x {
			pruneTyped(item, s, atom.List.ElementType)
		}
	}
}

// pruneBuiltin drops the fields r's type doesn't have from u.
func pruneBuiltin(r *resource, u map[string]any) {
	p, err := builtinTypes()
	if err != nil {
		return
	}
	rt := reflect.TypeOf(r.newObj()).Elem()
	name := util.ToRESTFriendlyName(rt.PkgPath() + "." + rt.Name())
	if _, ok := p.Schema.FindNamedType(name); ok {
		pruneTyped(u, &p.Schema, smdschema.TypeRef{NamedType: &name})
	}
}
