package apiserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	metav1validation "k8s.io/apimachinery/pkg/apis/meta/v1/validation"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/runtime/serializer/cbor/direct"
	"k8s.io/apimachinery/pkg/types"
	sigsjson "sigs.k8s.io/json"
	sigsyaml "sigs.k8s.io/yaml"

	"github.com/asc/sax/kube/internal/store"
)

// patchOptionsGK is what an invalid PATCH's options are reported as.
var patchOptionsGK = schema.GroupKind{Group: metav1.GroupName, Kind: "PatchOptions"}

// checkPatchOptions checks a PATCH's fieldManager and force, as
// Kubernetes does: apply needs a manager, and only apply may force.
func checkPatchOptions(r *http.Request, pt types.PatchType) (force bool, err error) {
	q := r.URL.Query()
	opts := metav1.PatchOptions{FieldManager: q.Get("fieldManager")}
	if f := q.Get("force"); f != "" {
		b, perr := strconv.ParseBool(f)
		if perr != nil {
			return false, apierrors.NewBadRequest(fmt.Sprintf("force must be true or false, not %q", f))
		}
		opts.Force, force = &b, b
	}
	if errs := metav1validation.ValidatePatchOptions(&opts, pt); len(errs) > 0 {
		return false, apierrors.NewInvalid(patchOptionsGK, "", errs)
	}
	return force, nil
}

// applyBody is an apply patch, YAML (or JSON) or CBOR, as JSON.
func applyBody(body []byte, pt types.PatchType) ([]byte, error) {
	if pt == types.ApplyCBORPatchType {
		var m map[string]any
		if err := direct.Unmarshal(body, &m); err != nil {
			return nil, apierrors.NewBadRequest("decode the CBOR apply patch: " + err.Error())
		}
		b, err := json.Marshal(m)
		if err != nil {
			return nil, apierrors.NewBadRequest("decode the CBOR apply patch: " + err.Error())
		}
		return b, nil
	}
	b, err := sigsyaml.YAMLToJSON(body)
	if err != nil {
		return nil, apierrors.NewBadRequest("decode the YAML apply patch: " + err.Error())
	}
	return b, nil
}

// applyPatch is the object an apply patch describes, without the fields
// the kind doesn't have (reported as o.fv says), and not defaulted: the
// applier owns only what it sent.
func (s *Server) applyPatch(t target, doc []byte, o writeOptions) (*unstructured.Unstructured, []string, error) {
	var tm metav1.TypeMeta
	if err := json.Unmarshal(doc, &tm); err != nil {
		return nil, nil, apierrors.NewBadRequest("the apply patch is not an object: " + err.Error())
	}
	if tm.APIVersion == "" || tm.Kind == "" {
		return nil, nil, apierrors.NewBadRequest("the apply patch must set apiVersion and kind")
	}
	if err := strictTyped(t.res, doc, o.fv); err != nil {
		return nil, nil, err
	}
	// decoded for its unknown and duplicate fields, which it reports
	_, warns, err := t.res.decodeObject(doc, o.fv)
	if err != nil {
		return nil, nil, err
	}
	var m map[string]any
	if err := sigsjson.UnmarshalCaseSensitivePreserveInts(doc, &m); err != nil {
		return nil, nil, apierrors.NewBadRequest("decode the apply patch: " + err.Error())
	}
	if t.res.custom != nil {
		if _, err := t.res.custom.prune(m); err != nil {
			return nil, nil, err
		}
	} else {
		pruneBuiltin(t.res, m)
	}
	u := &unstructured.Unstructured{Object: m}
	if err := placeIn(t, u); err != nil {
		return nil, nil, err
	}
	return u, warns, nil
}

// doApply is server-side apply: the patch merged into the object by
// field ownership, or a new object when there is none.
func (s *Server) doApply(r *http.Request, t target, pt types.PatchType, force bool) (runtime.Object, int, []string, error) {
	o, err := parseWriteOptions(r)
	if err != nil {
		return nil, 0, nil, err
	}
	body, err := readBody(r)
	if err != nil {
		return nil, 0, nil, err
	}
	yamlWarns, err := strictYAML(body, pt, o.fv)
	if err != nil {
		return nil, 0, nil, err
	}
	doc, err := applyBody(body, pt)
	if err != nil {
		return nil, 0, nil, err
	}
	patch, warns, err := s.applyPatch(t, doc, o)
	if err != nil {
		return nil, 0, nil, err
	}
	warns = append(yamlWarns, warns...)
	sub := t.sub
	fm, err := t.res.fieldManager(sub)
	if err != nil {
		return nil, 0, nil, apierrors.NewInternalError(err)
	}
	merge := func(live runtime.Object) (runtime.Object, error) {
		out, err := fm.Apply(live, patch.DeepCopy(), o.manager, force)
		if err != nil {
			return nil, applyErr(err)
		}
		return out, nil
	}
	o.applied = true
	for range 2 {
		obj, err := s.update(t, o, merge)
		if !apierrors.IsNotFound(err) || sub != "" {
			return obj, http.StatusOK, warns, err
		}
		obj, err = merge(emptyObject(t.res))
		if err != nil {
			return nil, 0, nil, err
		}
		obj, err = s.createObject(t, o, obj)
		if !apierrors.IsAlreadyExists(err) { // else made meanwhile: apply to it
			return obj, http.StatusCreated, warns, err
		}
	}
	return nil, 0, nil, storeErr(t, t.name, store.ErrConflict)
}

// strictYAML finds a YAML apply patch's duplicate keys, which YAMLToJSON
// drops: refused (Strict) or warnings (Warn), as Kubernetes reports them.
func strictYAML(body []byte, pt types.PatchType, fv fieldValidation) ([]string, error) {
	if pt != types.ApplyYAMLPatchType || fv == validateIgnore {
		return nil, nil
	}
	if err := sigsyaml.UnmarshalStrict(body, &map[string]any{}); err != nil {
		if fv == validateStrict {
			return nil, apierrors.NewBadRequest("error strict decoding YAML: " + err.Error())
		}
		return []string{err.Error()}, nil
	}
	return nil, nil
}

// strictTyped refuses, for Strict, a custom resource's apply patch with
// fields its schema doesn't declare, as Kubernetes' field manager does
// ("PATH: field not declared in schema"), before they are pruned.
func strictTyped(res *resource, doc []byte, fv fieldValidation) error {
	if res.custom == nil || res.custom.types == nil || fv != validateStrict {
		return nil
	}
	var m map[string]any
	if err := sigsjson.UnmarshalCaseSensitivePreserveInts(doc, &m); err != nil {
		return apierrors.NewBadRequest("decode the apply patch: " + err.Error())
	}
	u := &unstructured.Unstructured{Object: m}
	if _, err := res.custom.types.ObjectToTyped(u); err != nil {
		return apierrors.NewBadRequest(fmt.Sprintf("failed to create typed patch object (%s; %s): %v",
			types.NamespacedName{Namespace: u.GetNamespace(), Name: u.GetName()}, u.GroupVersionKind(), err))
	}
	return nil
}

// applyErr is an apply's error as an API error: a conflict's own (409
// with the managers and fields), others the request's fault.
func applyErr(err error) error {
	if _, ok := err.(apierrors.APIStatus); ok {
		return err
	}
	return apierrors.NewBadRequest(err.Error())
}

// keepApplied puts the managedFields an apply computed (in applied) on
// obj, which keepServerFields may have rebuilt from the live object.
func keepApplied(o writeOptions, obj, applied runtime.Object) {
	if !o.applied {
		return
	}
	am, _ := meta.Accessor(applied)
	m, _ := meta.Accessor(obj)
	m.SetManagedFields(am.GetManagedFields())
}
