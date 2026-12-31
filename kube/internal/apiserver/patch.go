package apiserver

import (
	"encoding/json"
	"fmt"
	"mime"
	"net/http"

	jsonpatch "gopkg.in/evanphx/json-patch.v4"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/strategicpatch"
)

// patch is PATCH: a JSON patch, a JSON merge patch or a strategic merge
// patch (kubectl apply's), applied to the current object, again on each
// retry; or a server-side apply (kubectl apply --server-side).
func (s *Server) patch(w http.ResponseWriter, r *http.Request, t target) {
	obj, code, warns, err := s.doAnyPatch(r, t)
	if err != nil {
		writeStatus(w, err)
		return
	}
	warn(w, warns)
	s.writeObject(w, r, t.res, code, obj)
}

// doAnyPatch is a patch or an apply, and the status to answer with: an
// apply that creates the object is 201.
func (s *Server) doAnyPatch(r *http.Request, t target) (runtime.Object, int, []string, error) {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return nil, 0, nil, unsupportedPatch(r.Header.Get("Content-Type"))
	}
	pt := types.PatchType(mt)
	force, err := checkPatchOptions(r, pt)
	if err != nil {
		return nil, 0, nil, err
	}
	if pt == types.ApplyYAMLPatchType || pt == types.ApplyCBORPatchType {
		return s.doApply(r, t, pt, force)
	}
	obj, warns, err := s.doPatch(r, t, pt)
	return obj, http.StatusOK, warns, err
}

func (s *Server) doPatch(r *http.Request, t target, pt types.PatchType) (runtime.Object, []string, error) {
	o, err := parseWriteOptions(r)
	if err != nil {
		return nil, nil, err
	}
	switch pt {
	case types.StrategicMergePatchType:
		if t.res.custom != nil { // nothing says how its lists merge
			return nil, nil, unsupportedPatch(string(pt))
		}
	case types.JSONPatchType, types.MergePatchType:
	default:
		return nil, nil, unsupportedPatch(string(pt))
	}
	body, err := readBody(r)
	if err != nil {
		return nil, nil, err
	}
	var warns []string
	obj, err := s.update(t, o, func(cur runtime.Object) (runtime.Object, error) {
		doc, err := json.Marshal(cur)
		if err != nil {
			return nil, apierrors.NewInternalError(err)
		}
		patched, err := patchDoc(doc, pt, body, t.res.newObj())
		if err != nil {
			return nil, err
		}
		obj, w, err := t.res.decodeObject(patched, o.fv)
		warns = w
		return obj, err
	})
	return obj, warns, err
}

func unsupportedPatch(ct string) error {
	return apierrors.NewGenericServerResponse(http.StatusUnsupportedMediaType, "patch", schemaGR(), "",
		fmt.Sprintf("the patch content type %q is not supported: use application/json-patch+json, application/merge-patch+json, application/strategic-merge-patch+json or application/apply-patch+yaml", ct), 0, false)
}

// patchDoc is JSON document doc with patch applied; schema (a Go type)
// is what a strategic merge patch merges by.
func patchDoc(doc []byte, pt types.PatchType, patch []byte, schema runtime.Object) ([]byte, error) {
	var out []byte
	var err error
	switch pt {
	case types.JSONPatchType:
		var p jsonpatch.Patch
		if p, err = jsonpatch.DecodePatch(patch); err == nil {
			out, err = p.Apply(doc)
		}
	case types.MergePatchType:
		out, err = jsonpatch.MergePatch(doc, patch)
	default:
		out, err = strategicpatch.StrategicMergePatch(doc, patch, schema)
	}
	if err != nil {
		return nil, apierrors.NewBadRequest("apply the patch: " + err.Error())
	}
	return out, nil
}
