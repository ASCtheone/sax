package apiserver

import (
	"encoding/json"
	"net/http"
	"strconv"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// collectionVerbs are what a stored kind supports besides deletecollection
// (namespaces have none: a namespace goes one at a time).
var collectionVerbs = metav1.Verbs{"create", "delete", "deletecollection", "get", "list", "patch", "update", "watch"}

// supportsDeleteCollection is whether res's collection can be deleted at
// once: every stored kind but namespaces.
func (r *resource) supportsDeleteCollection() bool {
	return r.serve == nil && r.handlers[""] == nil && !(r.gvk.Group == "" && r.plural == "namespaces")
}

// discoveryVerbs are res's verbs, as discovery lists them.
func (r *resource) discoveryVerbs() metav1.Verbs {
	switch {
	case r.verbs != nil:
		return r.verbs
	case r.supportsDeleteCollection():
		return collectionVerbs
	}
	return verbs
}

// deleteCollection is DELETE on a collection: every object the label and
// field selectors match is deleted, as one delete each (admission,
// preconditions, propagation), and the answer lists them as they were.
func (s *Server) deleteCollection(w http.ResponseWriter, r *http.Request, t target) {
	if !t.res.supportsDeleteCollection() {
		writeStatus(w, apierrors.NewMethodNotSupported(t.res.groupResource(), "deletecollection"))
		return
	}
	o, err := parseWriteOptions(r)
	if err != nil {
		writeStatus(w, err)
		return
	}
	pre, policy, grace, err := deleteOptions(r)
	if err != nil {
		writeStatus(w, err)
		return
	}
	sel, err := parseSelector(r.URL.Query(), t.res)
	if err != nil {
		writeStatus(w, err)
		return
	}
	page, err := s.collect(t, sel, 0, "", 0)
	if err != nil {
		writeStatus(w, err)
		return
	}
	deleted := make([]runtime.Object, 0, len(page.items))
	for _, item := range page.items {
		m, _ := meta.Accessor(item)
		it := target{res: t.res, ns: m.GetNamespace(), name: m.GetName()}
		obj, _, err := s.deleteObject(it, pre, policy, grace, o)
		if apierrors.IsNotFound(err) {
			continue // deleted meanwhile
		}
		if err != nil {
			writeStatus(w, err)
			return
		}
		deleted = append(deleted, obj)
	}
	writeList(w, t.res, metav1.ListMeta{ResourceVersion: strconv.FormatInt(page.revision, 10)}, deleted)
}

// writeList answers with items as res's list kind.
func writeList(w http.ResponseWriter, res *resource, lm metav1.ListMeta, items []runtime.Object) {
	raw := make([]json.RawMessage, 0, len(items))
	for _, obj := range items {
		b, err := json.Marshal(obj)
		if err != nil {
			writeStatus(w, apierrors.NewInternalError(err))
			return
		}
		raw = append(raw, b)
	}
	writeJSON(w, http.StatusOK, struct {
		metav1.TypeMeta `json:",inline"`
		Metadata        metav1.ListMeta   `json:"metadata"`
		Items           []json.RawMessage `json:"items"`
	}{metav1.TypeMeta{Kind: res.gvk.Kind + "List", APIVersion: res.gvk.GroupVersion().String()}, lm, raw})
}
