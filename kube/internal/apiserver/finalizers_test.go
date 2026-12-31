package apiserver

import (
	"net/http"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

// A delete marks an object with finalizers; taking the last off removes it.
func TestFinalizersHoldDelete(t *testing.T) {
	_, h := testServer(t)
	cm := configMap("held", nil)
	cm["metadata"].(map[string]any)["finalizers"] = []any{"example.com/hold", "orphan"}
	path := "/api/v1/namespaces/default/configmaps"
	expect(t, do(t, h, http.MethodPost, path, cm), 201, "")
	expect(t, do(t, h, http.MethodDelete, path+"/held", nil), 200, "")
	got := expect(t, do(t, h, http.MethodGet, path+"/held", nil), 200, "")
	if dig(got, "metadata", "deletionTimestamp") == nil || dig(got, "metadata", "deletionGracePeriodSeconds") != float64(0) {
		t.Fatalf("not marked: %v", got["metadata"])
	}
	// deleting again changes nothing
	expect(t, do(t, h, http.MethodDelete, path+"/held", nil), 200, "")
	// the GC's own finalizer holds nothing
	expect(t, do(t, h, http.MethodPatch, path+"/held", `{"metadata":{"finalizers":["orphan"]}}`, "Content-Type", mergePatch), 200, "")
	expect(t, do(t, h, http.MethodGet, path+"/held", nil), 404, "")
	// an object without finalizers goes at once; one whose finalizers
	// change but stay is kept
	cm = configMap("two", nil)
	cm["metadata"].(map[string]any)["finalizers"] = []any{"a.example.com/x", "b.example.com/y"}
	expect(t, do(t, h, http.MethodPost, path, cm), 201, "")
	expect(t, do(t, h, http.MethodDelete, path+"/two", nil), 200, "")
	expect(t, do(t, h, http.MethodPatch, path+"/two", `{"metadata":{"finalizers":["b.example.com/y"]}}`, "Content-Type", mergePatch), 200, "")
	expect(t, do(t, h, http.MethodGet, path+"/two", nil), 200, "")
}

// Deleting a namespace deletes its pods first: while a pod's finalizer
// holds it, the rest stays and the namespace says why; once it goes, so
// does the rest.
func TestNamespaceDeletesPodsFirst(t *testing.T) {
	_, h := testServer(t)
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces", map[string]any{"metadata": map[string]any{"name": "ord"}}), 201, "")
	p := pod("p")
	p["metadata"].(map[string]any)["finalizers"] = []any{"e2e.example.com/finalizer"}
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/ord/pods", p), 201, "")
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/ord/pods", pod("free")), 201, "")
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/ord/configmaps", configMap("cm", nil)), 201, "")
	expect(t, do(t, h, http.MethodDelete, "/api/v1/namespaces/ord", nil), 200, "")

	ns := expect(t, do(t, h, http.MethodGet, "/api/v1/namespaces/ord", nil), 200, "")
	if dig(ns, "status", "phase") != "Terminating" || !hasCondition(ns, string(corev1.NamespaceDeletionContentFailure)) {
		t.Fatalf("namespace: %v", ns["status"])
	}
	expect(t, do(t, h, http.MethodGet, "/api/v1/namespaces/ord/configmaps/cm", nil), 200, "")
	expect(t, do(t, h, http.MethodGet, "/api/v1/namespaces/ord/pods/free", nil), 404, "")
	held := expect(t, do(t, h, http.MethodGet, "/api/v1/namespaces/ord/pods/p", nil), 200, "")
	if dig(held, "metadata", "deletionTimestamp") == nil {
		t.Fatalf("pod not marked: %v", held["metadata"])
	}
	expect(t, do(t, h, http.MethodPatch, "/api/v1/namespaces/ord/pods/p", `{"metadata":{"finalizers":null}}`, "Content-Type", mergePatch), 200, "")
	expect(t, do(t, h, http.MethodGet, "/api/v1/namespaces/ord/pods/p", nil), 404, "")
	expect(t, do(t, h, http.MethodGet, "/api/v1/namespaces/ord/configmaps/cm", nil), 404, "")
	expect(t, do(t, h, http.MethodGet, "/api/v1/namespaces/ord", nil), 404, "")
}

func hasCondition(obj map[string]any, typ string) bool {
	conds, _ := dig(obj, "status", "conditions").([]any)
	for _, c := range conds {
		if c.(map[string]any)["type"] == typ && c.(map[string]any)["status"] == "True" {
			return true
		}
	}
	return false
}
