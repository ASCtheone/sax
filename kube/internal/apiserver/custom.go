package apiserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"

	apiextensionsinternal "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	schemacel "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/defaulting"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/objectmeta"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/pruning"
	apiextvalidation "k8s.io/apiextensions-apiserver/pkg/apiserver/validation"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/managedfields"
	"k8s.io/apimachinery/pkg/util/validation/field"
	celconfig "k8s.io/apiserver/pkg/apis/cel"
	sigsjson "sigs.k8s.io/json"
)

// customKind is what a kind without a Go type (a CRD's) has instead: the
// schema it is pruned, defaulted and validated by, and how it is stored.
// Its objects are *unstructured.Unstructured.
type customKind struct {
	crd string // the CRD's name
	// storage is the version objects are stored at; reading them at
	// another version only rewrites apiVersion (conversion None)
	storage string
	// webhook: the CRD converts through a webhook, which convert calls
	// (without convert, only the storage version is readable)
	webhook bool
	convert func(u *unstructured.Unstructured, apiVersion string) (*unstructured.Unstructured, error)
	// terminating: the CRD is being deleted, so it takes no new objects
	terminating bool
	schema      *customSchema
	// def is the CRD, which /openapi/v2 and /openapi/v3 are built from
	def *apiextensionsv1.CustomResourceDefinition
	// types convert its objects for server-side apply (nil: deduced)
	types managedfields.TypeConverter
}

// customSchema is a version's openAPIV3Schema, compiled.
type customSchema struct {
	structural *structuralschema.Structural
	validator  apiextvalidation.SchemaValidator
	// rules checks the x-kubernetes-validations; nil without any
	rules *schemacel.Validator
}

// compileSchema compiles a CRD version's schema; nil for none.
func compileSchema(v *apiextensionsv1.CustomResourceValidation) (*customSchema, error) {
	if v == nil || v.OpenAPIV3Schema == nil {
		return nil, nil
	}
	internal := &apiextensionsinternal.JSONSchemaProps{}
	if err := apiextensionsv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(v.OpenAPIV3Schema, internal, nil); err != nil {
		return nil, err
	}
	ss, err := structuralschema.NewStructural(internal)
	if err != nil {
		return nil, err
	}
	validator, _, err := apiextvalidation.NewSchemaValidator(internal)
	if err != nil {
		return nil, err
	}
	return &customSchema{structural: ss, validator: validator,
		rules: schemacel.NewValidator(ss, true, celconfig.PerCallLimit)}, nil
}

// newUnstructured is an empty object of no type yet.
func newUnstructured() runtime.Object {
	return &unstructured.Unstructured{Object: map[string]any{}}
}

// fromJSON is an object of r's kind from JSON: typed, or unstructured with
// its integers kept as int64.
func (r *resource) fromJSON(b []byte) (runtime.Object, error) {
	if r.custom == nil {
		obj := r.newObj()
		if err := json.Unmarshal(b, obj); err != nil {
			return nil, err
		}
		return obj, nil
	}
	var m map[string]any
	if err := sigsjson.UnmarshalCaseSensitivePreserveInts(b, &m); err != nil {
		return nil, err
	}
	if m == nil {
		m = map[string]any{}
	}
	return &unstructured.Unstructured{Object: m}, nil
}

// encode is obj as stored: a custom resource at its storage version.
func (r *resource) encode(obj runtime.Object) ([]byte, error) {
	if r.custom == nil {
		return encodeStored(obj)
	}
	if err := r.custom.convertible(r.gvk.Version); err != nil {
		return nil, err
	}
	u := obj.DeepCopyObject().(*unstructured.Unstructured)
	u.SetAPIVersion(r.gvk.GroupVersion().String())
	u, err := r.custom.toVersion(u, r.gvk.Group, r.custom.storage)
	if err != nil {
		return nil, err
	}
	return encodeStored(u)
}

// convertible is an error when objects can't be turned into version v.
func (c *customKind) convertible(v string) error {
	if !c.webhook || v == c.storage || c.convert != nil {
		return nil
	}
	return apierrors.NewGenericServerResponse(http.StatusNotImplemented, "", schema.GroupResource{}, "",
		fmt.Sprintf("%s: webhook conversion is not supported yet: use version %s", c.crd, c.storage), 0, false)
}

// fromStorage makes a stored custom resource one of version v: its
// apiVersion rewritten, its defaults filled in (as Kubernetes does on
// every read, for defaults added to the schema since).
func (c *customKind) fromStorage(u *unstructured.Unstructured, v string) error {
	if gv, err := schema.ParseGroupVersion(u.GetAPIVersion()); err == nil && gv.Version != v {
		if err := c.convertible(v); err != nil {
			return err
		}
		out, err := c.toVersion(u, gv.Group, v)
		if err != nil {
			return err
		}
		u.Object = out.Object
	}
	if c.schema != nil {
		defaulting.Default(u.Object, c.schema.structural)
	}
	return nil
}

// decode is a custom resource from a request body: duplicate fields and
// the fields its schema doesn't know (which are dropped) are reported as
// fv says, and defaults filled in.
func (c *customKind) decode(data []byte, fv fieldValidation) (*unstructured.Unstructured, []string, error) {
	var m map[string]any
	strict, err := sigsjson.UnmarshalStrict(data, &m, sigsjson.DisallowDuplicateFields)
	if err != nil {
		return nil, nil, apierrors.NewBadRequest("decode the body: " + err.Error())
	}
	if m == nil {
		return nil, nil, apierrors.NewBadRequest("decode the body: the body is not a JSON object")
	}
	var msgs []string
	for _, e := range strict {
		msgs = append(msgs, e.Error())
	}
	unknown, err := c.prune(m)
	if err != nil {
		return nil, nil, err
	}
	for _, p := range unknown {
		msgs = append(msgs, fmt.Sprintf("unknown field %q", p))
	}
	if c.schema != nil {
		defaulting.Default(m, c.schema.structural)
	}
	var warnings []string
	if len(msgs) > 0 && fv != validateIgnore {
		if fv == validateStrict {
			return nil, nil, apierrors.NewBadRequest("strict decoding error: " + strings.Join(msgs, ", "))
		}
		warnings = msgs
	}
	return &unstructured.Unstructured{Object: m}, warnings, nil
}

// prune drops the fields the schema doesn't know, but where it keeps
// unknown fields (x-kubernetes-preserve-unknown-fields), and checks the
// object's metadata, and that of the resources it embeds; it returns the
// paths of what it dropped.
func (c *customKind) prune(m map[string]any) ([]string, error) {
	var ss *structuralschema.Structural
	if c.schema != nil {
		ss = c.schema.structural
	}
	ferr, unknown := objectmeta.CoerceWithOptions(nil, m, ss, true, objectmeta.CoerceOptions{ReturnUnknownFieldPaths: true})
	if ferr != nil {
		return nil, apierrors.NewBadRequest("decode the body: " + ferr.Error())
	}
	if ss != nil {
		unknown = append(unknown, pruning.PruneWithOptions(m, ss, true, structuralschema.UnknownFieldPathOptions{TrackUnknownFieldPaths: true})...)
		defaulting.PruneNonNullableNullsWithoutDefaults(m, ss)
	}
	return unknown, nil
}

// validate checks a custom resource against its schema: types, formats
// and value limits, list types, the metadata of embedded resources and
// the CEL rules; on update, ratcheting (see validateObject).
func (c *customKind) validate(obj, old runtime.Object) field.ErrorList {
	if c.schema == nil {
		return nil
	}
	var oldObj map[string]any
	if o, ok := old.(*unstructured.Unstructured); ok {
		oldObj = o.Object
	}
	return c.schema.validateObject(obj.(*unstructured.Unstructured).Object, oldObj)
}

// customSpecChanged is whether a custom resource changed in more than its
// metadata and status: what counts in its generation, as in Kubernetes.
func customSpecChanged(a, b map[string]any) bool {
	strip := func(m map[string]any) map[string]any {
		out := make(map[string]any, len(m))
		for k, v := range m {
			if k != "metadata" && k != "status" {
				out[k] = v
			}
		}
		return out
	}
	return !reflect.DeepEqual(strip(a), strip(b))
}
