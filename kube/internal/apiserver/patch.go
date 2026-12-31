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
// retry.
func (s *Server) patch(w http.ResponseWriter, r *http.Request, t target) {
	obj, warns, err := s.doPatch(r, t)
	if err != nil {
		writeStatus(w, err)
		return
	}
	warn(w, warns)
	s.writeObject(w, r, t.res, http.StatusOK, obj)
}

func (s *Server) doPatch(r *http.Request, t target) (runtime.Object, []string, error) {
	o, err := parseWriteOptions(r)
	if err != nil {
		return nil, nil, err
	}
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return nil, nil, unsupportedPatch(r.Header.Get("Content-Type"))
	}
	pt := types.PatchType(mt)
	switch pt {
	case types.StrategicMergePatchType:
		if t.res.custom != nil { // nothing says how its lists merge
			return nil, nil, unsupportedPatch(mt)
		}
	case types.JSONPatchType, types.MergePatchType:
	case types.ApplyYAMLPatchType, types.ApplyCBORPatchType:
		return nil, nil, apierrors.NewGenericServerResponse(http.StatusUnsupportedMediaType, "patch", t.res.groupResource(), t.name,
			"server-side apply is not supported yet: use kubectl apply without --server-side", 0, false)
	default:
		return nil, nil, unsupportedPatch(mt)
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
		fmt.Sprintf("the patch content type %q is not supported: use application/json-patch+json, application/merge-patch+json or application/strategic-merge-patch+json", ct), 0, false)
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
