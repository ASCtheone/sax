package dashboard

import (
	"net/http"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"
)

var (
	gvkCRD    = schema.GroupVersionKind{Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition"}
	gvkGadget = schema.GroupVersionKind{Group: "example.com", Version: "v1", Kind: "Gadget"}
)

func gadgetCRD() runtime.Object {
	return unstr(gvkCRD, "", "gadgets.example.com", map[string]any{"spec": map[string]any{
		"group": "example.com", "scope": "Namespaced",
		"names": map[string]any{"kind": "Gadget", "plural": "gadgets"},
		"versions": []any{
			map[string]any{"name": "v1alpha1", "served": false, "storage": false},
			map[string]any{"name": "v1", "served": true, "storage": true, "additionalPrinterColumns": []any{
				map[string]any{"name": "Size", "type": "integer", "jsonPath": ".spec.size"},
				map[string]any{"name": "Color", "type": "string", "jsonPath": ".spec.color"},
				map[string]any{"name": "Wide", "type": "string", "jsonPath": ".spec.x", "priority": int64(1)},
				map[string]any{"name": "Bad", "type": "string", "jsonPath": "{{"},
			}},
		},
	}})
}

func gadget(ns, name string, size int64) runtime.Object {
	return unstr(gvkGadget, ns, name, map[string]any{"spec": map[string]any{"size": size}})
}

func TestCRDsAndTheirObjects(t *testing.T) {
	r := newRig(t, nil, gadgetCRD(), gadget("default", "b", 2), gadget("default", "a", 1), gadget("other", "c", 3))
	var crds []crdRow
	r.get(t, "/api/crds", &crds)
	if len(crds) != 1 || crds[0].Kind != "Gadget" || crds[0].Version != "v1" || !crds[0].Namespaced || crds[0].Resource != "gadgets" {
		t.Fatalf("crds %+v", crds)
	}
	var tbl customTable
	r.get(t, "/api/custom?group=example.com&resource=gadgets&ns=default", &tbl)
	if tbl.Kind != "Gadget" || len(tbl.Columns) != 2 || tbl.Columns[0].Name != "Size" || tbl.Columns[1].Name != "Color" {
		t.Fatalf("columns %+v (priority 1 and a bad path are left out)", tbl.Columns)
	}
	if len(tbl.Rows) != 2 || tbl.Rows[0].Ref.Name != "a" || tbl.Rows[0].Cells[0] != "1" || tbl.Rows[0].Cells[1] != "" ||
		tbl.Rows[0].Ref.Group != "example.com" || tbl.Rows[0].Ref.Resource != "gadgets" {
		t.Errorf("rows %+v", tbl.Rows)
	}
	r.get(t, "/api/custom?group=example.com&resource=gadgets", &tbl)
	if len(tbl.Rows) != 3 {
		t.Errorf("every namespace: %d rows", len(tbl.Rows))
	}
}

func TestCustomRefusals(t *testing.T) {
	r := newRig(t, nil, gadgetCRD())
	for path, code := range map[string]int{
		"/api/custom?group=example.com":                                     http.StatusBadRequest,
		"/api/custom?group=example.com&resource=nope":                       http.StatusNotFound,
		"/api/custom?group=example.com&resource=gadgets&version=v1alpha1":   http.StatusBadRequest,
		"/api/custom?group=example.com&resource=gadgets&version=v9":         http.StatusBadRequest,
		"/api/object?version=v1&resource=pods&namespace=default&name=gone":  http.StatusNotFound,
		"/api/object?version=v1&resource=pods&namespace=default":            http.StatusBadRequest,
		"/api/object?version=v1&resource=pods&namespace=default&name=a%2Fb": http.StatusBadRequest,
	} {
		if rec := r.do(t, http.MethodGet, path, "", true); rec.Code != code {
			t.Errorf("%s: %d, want %d: %s", path, rec.Code, code, rec.Body)
		}
	}
	r.dyn.PrependReactor("list", "customresourcedefinitions", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, forbidden("customresourcedefinitions")
	})
	if rec := r.do(t, http.MethodGet, "/api/crds", "", true); rec.Code != http.StatusForbidden {
		t.Errorf("crds refused: %d", rec.Code)
	}
}

func TestObjectIsYAMLWithoutManagedFields(t *testing.T) {
	g := unstr(gvkGadget, "default", "a", map[string]any{"spec": map[string]any{"size": int64(1)}})
	g.Object["metadata"].(map[string]any)["managedFields"] = []any{map[string]any{"manager": "kubectl"}}
	r := newRig(t, nil, g)
	rec := r.do(t, http.MethodGet, "/api/object?group=example.com&version=v1&resource=gadgets&namespace=default&name=a", "", true)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "kind: Gadget") || !strings.Contains(body, "size: 1") ||
		strings.Contains(body, "managedFields") || rec.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Errorf("%d %q", rec.Code, body)
	}
}

func TestServedVersion(t *testing.T) {
	crd, err := toCRD(gadgetCRD().(*unstructured.Unstructured))
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := servedVersion(crd, ""); !ok || v.Name != "v1" {
		t.Errorf("default: %v %v", v.Name, ok)
	}
	crd.Spec.Versions[1].Storage = false
	if v, ok := servedVersion(crd, ""); !ok || v.Name != "v1" {
		t.Errorf("no storage version: the first served, got %v %v", v.Name, ok)
	}
	crd.Spec.Versions[1].Served = false
	if _, ok := servedVersion(crd, ""); ok {
		t.Error("none served")
	}
}
