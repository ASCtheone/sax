package apiserver

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/asc/sax/kube/internal/store"
)

// editCRD is widgetCRD with edit applied to its spec.
func editCRD(edit func(spec map[string]any)) map[string]any {
	crd := widgetCRD()
	edit(crd["spec"].(map[string]any))
	return crd
}

func firstVersion(spec map[string]any) map[string]any {
	return spec["versions"].([]any)[0].(map[string]any)
}

func TestCRDValidation(t *testing.T) {
	_, h := testServer(t)
	for _, tc := range []struct {
		name string
		crd  map[string]any
		want string
	}{
		{"name", editCRD(func(spec map[string]any) { spec["group"] = "example.org" }), "metadata.name"},
		{"group", func() map[string]any {
			crd := editCRD(func(spec map[string]any) { spec["group"] = "nodot" })
			crd["metadata"] = map[string]any{"name": "widgets.nodot"}
			return crd
		}(), "spec.group"},
		{"plural", editCRD(func(spec map[string]any) { spec["names"].(map[string]any)["plural"] = "Widgets" }), "spec.names.plural"},
		{"kind", editCRD(func(spec map[string]any) { spec["names"].(map[string]any)["kind"] = "" }), "spec.names.kind"},
		{"listKind", editCRD(func(spec map[string]any) { spec["names"].(map[string]any)["listKind"] = "Widget" }), "spec.names.listKind"},
		{"shortName", editCRD(func(spec map[string]any) { spec["names"].(map[string]any)["shortNames"] = []any{"a b"} }), "spec.names.shortNames[0]"},
		{"scope", editCRD(func(spec map[string]any) { spec["scope"] = "Everywhere" }), "spec.scope"},
		{"conversion", editCRD(func(spec map[string]any) { spec["conversion"] = map[string]any{"strategy": "Magic"} }), "spec.conversion.strategy"},
		{"no versions", editCRD(func(spec map[string]any) { spec["versions"] = []any{} }), "spec.versions"},
		{"two storage", editCRD(func(spec map[string]any) { spec["versions"].([]any)[1].(map[string]any)["storage"] = true }), "exactly one"},
		{"none served", editCRD(func(spec map[string]any) {
			for _, v := range spec["versions"].([]any) {
				v.(map[string]any)["served"] = false
			}
		}), "served"},
		{"duplicate version", editCRD(func(spec map[string]any) { spec["versions"].([]any)[1].(map[string]any)["name"] = "v1" }), "Duplicate"},
		{"no schema", editCRD(func(spec map[string]any) { delete(firstVersion(spec), "schema") }), "schemas are required"},
		{"not structural", editCRD(func(spec map[string]any) {
			firstVersion(spec)["schema"] = map[string]any{"openAPIV3Schema": map[string]any{"type": "object",
				"properties": map[string]any{"spec": map[string]any{"properties": map[string]any{}}}}}
		}), "spec.versions[0].schema.openAPIV3Schema.properties[spec].type"},
		{"bad default", editCRD(func(spec map[string]any) {
			firstVersion(spec)["schema"] = map[string]any{"openAPIV3Schema": map[string]any{"type": "object",
				"properties": map[string]any{"spec": map[string]any{"type": "object", "properties": map[string]any{
					"n": map[string]any{"type": "integer", "default": "x"}}}}}}
		}), "default"},
		{"column type", editCRD(func(spec map[string]any) {
			firstVersion(spec)["additionalPrinterColumns"] = []any{map[string]any{"name": "X", "type": "map", "jsonPath": ".spec"}}
		}), "additionalPrinterColumns[0].type"},
		{"column path", editCRD(func(spec map[string]any) {
			firstVersion(spec)["additionalPrinterColumns"] = []any{map[string]any{"name": "X", "type": "string", "jsonPath": "{{"}}
		}), "additionalPrinterColumns[0].jsonPath"},
		{"scale paths", editCRD(func(spec map[string]any) {
			firstVersion(spec)["subresources"] = map[string]any{"scale": map[string]any{"specReplicasPath": ".replicas",
				"statusReplicasPath": ".status", "labelSelectorPath": ".metadata.x"}}
		}), "specReplicasPath"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := expect(t, do(t, h, http.MethodPost, crdsPath, tc.crd), 422, metav1.StatusReasonInvalid)
			if !strings.Contains(fmt.Sprint(m["message"]), tc.want) {
				t.Fatalf("want %q in %v", tc.want, m["message"])
			}
		})
	}
}

func TestCRDUpdate(t *testing.T) {
	s, h := testServer(t)
	syncing(t, s)
	crd := expect(t, do(t, h, http.MethodPost, crdsPath, widgetCRD()), 201, "")
	// move the storage version to v1beta1: both stay stored versions
	vs := crd["spec"].(map[string]any)["versions"].([]any)
	vs[0].(map[string]any)["storage"], vs[1].(map[string]any)["storage"] = false, true
	crd = expect(t, do(t, h, http.MethodPut, crdsPath+"/widgets.example.com", crd), 200, "")
	if fmt.Sprint(dig(crd, "status", "storedVersions")) != "[v1 v1beta1]" || dig(crd, "metadata", "generation") != 2.0 {
		t.Fatalf("stored versions: %v", dig(crd, "status"))
	}
	expect(t, do(t, h, http.MethodPost, "/apis/example.com/v1/namespaces/default/widgets", widget("a", nil)), 201, "")
	if kv, _ := s.st.Get("/registry/example.com/widgets/default/a"); !strings.Contains(string(kv.Value), "example.com/v1beta1") {
		t.Fatalf("stored: %s", kv.Value)
	}
	// v1 may not go while objects may be stored at it
	crd["spec"].(map[string]any)["versions"] = vs[1:]
	expect(t, do(t, h, http.MethodPut, crdsPath+"/widgets.example.com", crd), 422, metav1.StatusReasonInvalid)
	immutable := editCRD(func(spec map[string]any) { spec["scope"] = "Cluster" })
	immutable["metadata"] = crd["metadata"]
	expect(t, do(t, h, http.MethodPut, crdsPath+"/widgets.example.com", immutable), 422, metav1.StatusReasonInvalid)
	// a strategic merge patch to the CRD itself works: it has a Go type
	p := expect(t, do(t, h, http.MethodPatch, crdsPath+"/widgets.example.com", `{"metadata":{"labels":{"a":"b"}}}`,
		"Content-Type", "application/strategic-merge-patch+json"), 200, "")
	if dig(p, "metadata", "labels", "a") != "b" {
		t.Fatalf("patch: %v", p)
	}
	tbl := expect(t, do(t, h, http.MethodGet, crdsPath, nil, "Accept", "application/json;as=Table;g=meta.k8s.io;v=v1"), 200, "")
	if cells := fmt.Sprint(tbl["rows"].([]any)[0].(map[string]any)["cells"]); !strings.Contains(cells, "widgets.example.com 2026-12-29T12:00:00Z") {
		t.Fatalf("table: %v", cells)
	}
}

func TestCRDNameConflicts(t *testing.T) {
	s, h := testServer(t)
	syncing(t, s)
	expect(t, do(t, h, http.MethodPost, crdsPath, widgetCRD()), 201, "")
	// another plural with the same kind in the group: not accepted, not served
	other := editCRD(func(spec map[string]any) { spec["names"].(map[string]any)["plural"] = "gizmos" })
	other["metadata"] = map[string]any{"name": "gizmos.example.com"}
	got := expect(t, do(t, h, http.MethodPost, crdsPath, other), 201, "")
	if condition(got, "NamesAccepted") != "False" || condition(got, "Established") != "False" {
		t.Fatalf("conflict: %v", dig(got, "status"))
	}
	expect(t, do(t, h, http.MethodGet, "/apis/example.com/v1/gizmos", nil), 404, metav1.StatusReasonNotFound)
	// a built-in kind's names in its group
	builtin := map[string]any{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition",
		"metadata": map[string]any{"name": "ingresses.networking.k8s.io"},
		"spec": map[string]any{"group": "networking.k8s.io", "scope": "Namespaced",
			"names":    map[string]any{"plural": "ingresses", "kind": "Thing"},
			"versions": []any{map[string]any{"name": "v1alpha1", "served": true, "storage": true, "schema": map[string]any{"openAPIV3Schema": map[string]any{"type": "object"}}}}}}
	if got := expect(t, do(t, h, http.MethodPost, crdsPath, builtin), 201, ""); condition(got, "NamesAccepted") != "False" {
		t.Fatalf("built-in conflict: %v", dig(got, "status"))
	}
}

func TestCRDWebhookConversion(t *testing.T) {
	s, h := testServer(t)
	syncing(t, s)
	crd := editCRD(func(spec map[string]any) {
		spec["conversion"] = map[string]any{"strategy": "Webhook", "webhook": map[string]any{"conversionReviewVersions": []any{"v1"},
			"clientConfig": map[string]any{"url": "https://convert.example.com"}}}
	})
	expect(t, do(t, h, http.MethodPost, crdsPath, crd), 201, "")
	expect(t, do(t, h, http.MethodPost, "/apis/example.com/v1/namespaces/default/widgets", widget("a", nil)), 201, "")
	m := expect(t, do(t, h, http.MethodGet, "/apis/example.com/v1beta1/namespaces/default/widgets/a", nil), 501, "")
	if !strings.Contains(fmt.Sprint(m["message"]), "not supported yet") {
		t.Fatalf("conversion: %v", m)
	}
	b := widget("b", nil)
	b["apiVersion"] = "example.com/v1beta1"
	expect(t, do(t, h, http.MethodPost, "/apis/example.com/v1beta1/namespaces/default/widgets", b), 501, "")
}

// TestCRDOnEveryServer is two servers on one store, as on Raft: one makes
// a CRD, the other serves it from the store's watch.
func TestCRDOnEveryServer(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "k.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	a, b := New(st, Build{}), New(st, Build{})
	if err := a.Init(); err != nil {
		t.Fatal(err)
	}
	syncing(t, b)
	ha, hb := a.Handler(), b.Handler()
	expect(t, do(t, ha, http.MethodPost, crdsPath, widgetCRD()), 201, "")
	eventually(t, func() bool { return do(t, hb, http.MethodGet, "/apis/example.com/v1", nil).Code == 200 })
	expect(t, do(t, hb, http.MethodPost, "/apis/example.com/v1/namespaces/default/widgets", widget("a", nil)), 201, "")
	expect(t, do(t, ha, http.MethodGet, "/apis/example.com/v1/namespaces/default/widgets/a", nil), 200, "")
	expect(t, do(t, ha, http.MethodDelete, crdsPath+"/widgets.example.com", nil), 200, "")
	eventually(t, func() bool { return do(t, hb, http.MethodGet, "/apis/example.com/v1", nil).Code == 404 })
}

// TestCRDWithoutSync: a server not following CRDs still serves one it
// finds in the store when asked for its kind.
func TestCRDWithoutSync(t *testing.T) {
	_, h := testServer(t)
	expect(t, do(t, h, http.MethodPost, crdsPath, widgetCRD()), 201, "")
	expect(t, do(t, h, http.MethodPost, "/apis/example.com/v1/namespaces/default/widgets", widget("a", nil)), 201, "")
	expect(t, do(t, h, http.MethodGet, "/apis/example.com/v1", nil), 200, "")
	expect(t, do(t, h, http.MethodGet, "/apis/nodot/v1/things", nil), 404, metav1.StatusReasonNotFound)
}

func TestCustomResourceOwners(t *testing.T) {
	s, h := testServer(t)
	syncing(t, s)
	expect(t, do(t, h, http.MethodPost, crdsPath, widgetCRD()), 201, "")
	owner := expect(t, do(t, h, http.MethodPost, "/apis/example.com/v1/namespaces/default/widgets", widget("owner", nil)), 201, "")
	ref := []any{map[string]any{"apiVersion": "example.com/v1", "kind": "Widget", "name": "owner", "uid": dig(owner, "metadata", "uid")}}
	dep := cm("dep", nil)
	dep["metadata"].(map[string]any)["ownerReferences"] = ref
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/default/configmaps", dep), 201, "")
	child := widget("child", nil)
	child["metadata"].(map[string]any)["ownerReferences"] = ref
	expect(t, do(t, h, http.MethodPost, "/apis/example.com/v1/namespaces/default/widgets", child), 201, "")
	expect(t, do(t, h, http.MethodDelete, "/apis/example.com/v1/namespaces/default/widgets/owner?propagationPolicy=Orphan", nil), 200, "")
	for _, p := range []string{"/api/v1/namespaces/default/configmaps/dep", "/apis/example.com/v1/namespaces/default/widgets/child"} {
		if got := expect(t, do(t, h, http.MethodGet, p, nil), 200, ""); dig(got, "metadata", "ownerReferences") != nil {
			t.Fatalf("%s still owned: %v", p, got)
		}
	}
}

func eventually(t *testing.T, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
	}
}
