package apiserver

import (
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"reflect"

	autoscalingv1 "k8s.io/api/autoscaling/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// asMap is obj as a JSON object.
func asMap(obj runtime.Object) (map[string]any, error) {
	b, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	return m, json.Unmarshal(b, &m)
}

// withStatus is base with from's status (none if from has none): a write
// to an object keeps its status (from: the current object), a write to
// /status keeps everything else (base: the current object).
func withStatus(res *resource, base, from runtime.Object) (runtime.Object, error) {
	bm, err := asMap(base)
	if err != nil {
		return nil, err
	}
	fm, err := asMap(from)
	if err != nil {
		return nil, err
	}
	if st, ok := fm["status"]; ok {
		bm["status"] = st
	} else {
		delete(bm, "status")
	}
	b, err := json.Marshal(bm)
	if err != nil {
		return nil, err
	}
	out, err := res.fromJSON(b)
	if err != nil {
		return nil, err
	}
	out.GetObjectKind().SetGroupVersionKind(res.gvk)
	return out, nil
}

// clearStatus is obj without a status, for a create: the status is the
// server's (and the controllers').
func clearStatus(res *resource, obj runtime.Object) (runtime.Object, error) {
	return withStatus(res, obj, res.newObj())
}

// specChanged is whether a and b's specs differ (for generation).
func specChanged(res *resource, a, b runtime.Object) (bool, error) {
	am, err := asMap(a)
	if err != nil {
		return false, err
	}
	bm, err := asMap(b)
	if err != nil {
		return false, err
	}
	if res.custom != nil {
		return customSpecChanged(am, bm), nil
	}
	return !reflect.DeepEqual(am["spec"], bm["spec"]), nil
}

// keepServerFields makes obj, the new version of cur, keep what the
// request may not change: the status for a write to the object, all but
// the status for a write to /status; and counts the generation.
func keepServerFields(t target, obj, cur runtime.Object) (runtime.Object, error) {
	var err error
	switch {
	case t.sub != "" && t.res.subWrites[t.sub] != nil:
		obj, err = t.res.subWrites[t.sub](cur, obj)
	case t.sub == "status":
		var out runtime.Object
		out, err = withStatus(t.res, cur, obj)
		if err == nil && t.res.custom == nil {
			keepStatusWriteMeta(out, obj)
		}
		obj = out
	case t.res.status:
		obj, err = withStatus(t.res, obj, cur)
	}
	if err != nil || !t.res.hasSpec {
		return obj, err
	}
	changed, err := specChanged(t.res, obj, cur)
	if err != nil {
		return nil, err
	}
	m, _ := meta.Accessor(obj)
	cm, _ := meta.Accessor(cur)
	m.SetGeneration(cm.GetGeneration())
	if changed {
		m.SetGeneration(cm.GetGeneration() + 1)
	}
	return obj, nil
}

// keepStatusWriteMeta gives out the labels and annotations a write to a
// built-in kind's /status brought (written): upstream's status strategies
// reset only the spec, and conformance's status lifecycle tests patch
// both through /status. Custom resources' keep none, as upstream's.
func keepStatusWriteMeta(out, written runtime.Object) {
	m, err1 := meta.Accessor(out)
	w, err2 := meta.Accessor(written)
	if err1 != nil || err2 != nil {
		return
	}
	m.SetLabels(w.GetLabels())
	m.SetAnnotations(w.GetAnnotations())
}

// toScale is obj's autoscaling/v1 Scale.
func toScale(res *resource, obj runtime.Object) *autoscalingv1.Scale {
	m, _ := meta.Accessor(obj)
	spec, status, sel := res.scale.get(obj)
	return &autoscalingv1.Scale{
		TypeMeta: metav1.TypeMeta{Kind: "Scale", APIVersion: autoscalingv1.SchemeGroupVersion.String()},
		ObjectMeta: metav1.ObjectMeta{Name: m.GetName(), Namespace: m.GetNamespace(), UID: m.GetUID(),
			ResourceVersion: m.GetResourceVersion(), CreationTimestamp: m.GetCreationTimestamp()},
		Spec:   autoscalingv1.ScaleSpec{Replicas: spec},
		Status: autoscalingv1.ScaleStatus{Replicas: status, Selector: sel},
	}
}

// serveScale is /scale: GET reads the replicas, PUT and PATCH set them
// (kubectl scale).
func (s *Server) serveScale(w http.ResponseWriter, r *http.Request, t target) {
	main := target{res: t.res, ns: t.ns, name: t.name}
	var obj runtime.Object
	var err error
	switch r.Method {
	case http.MethodGet:
		obj, err = s.load(main)
	case http.MethodPut, http.MethodPatch:
		obj, err = s.writeScale(r, main)
	default:
		err = apierrors.NewMethodNotSupported(t.res.groupResource(), "scale")
	}
	if err != nil {
		writeStatus(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toScale(t.res, obj))
}

// load is t's object as stored.
func (s *Server) load(t target) (runtime.Object, error) {
	kv, err := s.st.Get(t.res.key(t.ns, t.name))
	if err != nil {
		return nil, storeErr(t, t.name, err)
	}
	return t.res.decodeStored(kv)
}

// writeScale sets t's replicas from a Scale (PUT) or a patch to it
// (PATCH); the Scale's resourceVersion, if set, is a precondition.
func (s *Server) writeScale(r *http.Request, t target) (runtime.Object, error) {
	o, err := parseWriteOptions(r)
	if err != nil {
		return nil, err
	}
	var body []byte
	var pt types.PatchType
	if r.Method == http.MethodPatch {
		mt, _, perr := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if pt = types.PatchType(mt); perr != nil || (pt != types.JSONPatchType && pt != types.MergePatchType && pt != types.StrategicMergePatchType) {
			return nil, unsupportedPatch(r.Header.Get("Content-Type"))
		}
		body, err = readBody(r)
	} else {
		body, err = bodyJSON(r)
	}
	if err != nil {
		return nil, err
	}
	o.managerSub = "scale" // the parent records who scaled it
	return s.update(t, o, func(cur runtime.Object) (runtime.Object, error) {
		in := body
		if pt != "" {
			doc, err := json.Marshal(toScale(t.res, cur))
			if err != nil {
				return nil, apierrors.NewInternalError(err)
			}
			if in, err = patchDoc(doc, pt, body, &autoscalingv1.Scale{}); err != nil {
				return nil, err
			}
		}
		var sc autoscalingv1.Scale
		if err := json.Unmarshal(in, &sc); err != nil {
			return nil, apierrors.NewBadRequest("decode the Scale: " + err.Error())
		}
		if sc.Name != "" && sc.Name != t.name {
			return nil, apierrors.NewBadRequest(fmt.Sprintf("the name of the object (%s) does not match the name on the URL (%s)", sc.Name, t.name))
		}
		if sc.Spec.Replicas < 0 {
			return nil, apierrors.NewInvalid(autoscalingv1.SchemeGroupVersion.WithKind("Scale").GroupKind(), t.name,
				field.ErrorList{field.Invalid(field.NewPath("spec", "replicas"), sc.Spec.Replicas, "must be greater than or equal to 0")})
		}
		t.res.scale.set(cur, sc.Spec.Replicas)
		m, _ := meta.Accessor(cur)
		m.SetResourceVersion(sc.ResourceVersion) // "": no precondition
		return cur, nil
	})
}
