package apiserver

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/asc/sax/kube/internal/store"
)

var storeAll = store.ListOptions{}

const crdsPath = "/apis/apiextensions.k8s.io/v1/customresourcedefinitions"

// widgetSchema is a schema with what CRDs use: defaults, int-or-string,
// an embedded resource, preserved unknown fields and a list map.
func widgetSchema() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{
		"spec": map[string]any{"type": "object", "properties": map[string]any{
			"replicas": map[string]any{"type": "integer", "minimum": 0},
			"size":     map[string]any{"type": "string", "default": "small", "enum": []any{"small", "large"}},
			"port":     map[string]any{"x-kubernetes-int-or-string": true},
			"selector": map[string]any{"type": "string"},
			"template": map[string]any{"type": "object", "x-kubernetes-embedded-resource": true, "x-kubernetes-preserve-unknown-fields": true},
			"extra":    map[string]any{"type": "object", "x-kubernetes-preserve-unknown-fields": true},
			"ports": map[string]any{"type": "array", "x-kubernetes-list-type": "map", "x-kubernetes-list-map-keys": []any{"name"},
				"items": map[string]any{"type": "object", "required": []any{"name"}, "properties": map[string]any{
					"name": map[string]any{"type": "string"}, "port": map[string]any{"type": "integer"}}}},
		}},
		"status": map[string]any{"type": "object", "properties": map[string]any{
			"replicas": map[string]any{"type": "integer"}, "phase": map[string]any{"type": "string"}}},
	}}
}

// widgetCRD is widgets.example.com: namespaced, v1 stored and v1beta1
// served too, with status and scale, and printer columns.
func widgetCRD() map[string]any {
	version := func(name string, storage bool) map[string]any {
		return map[string]any{"name": name, "served": true, "storage": storage,
			"schema": map[string]any{"openAPIV3Schema": widgetSchema()},
			"subresources": map[string]any{"status": map[string]any{}, "scale": map[string]any{
				"specReplicasPath": ".spec.replicas", "statusReplicasPath": ".status.replicas", "labelSelectorPath": ".spec.selector"}},
			"additionalPrinterColumns": []any{
				map[string]any{"name": "Size", "type": "string", "jsonPath": ".spec.size"},
				map[string]any{"name": "Replicas", "type": "integer", "jsonPath": ".spec.replicas"},
				map[string]any{"name": "Phase", "type": "string", "jsonPath": ".status.phase", "priority": 1}},
			"selectableFields": []any{map[string]any{"jsonPath": ".spec.size"}},
		}
	}
	return map[string]any{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition",
		"metadata": map[string]any{"name": "widgets.example.com"},
		"spec": map[string]any{"group": "example.com", "scope": "Namespaced",
			"names":    map[string]any{"plural": "widgets", "kind": "Widget", "shortNames": []any{"wd"}, "categories": []any{"all"}},
			"versions": []any{version("v1", true), version("v1beta1", false)}}}
}

func widget(name string, spec map[string]any) map[string]any {
	return map[string]any{"apiVersion": "example.com/v1", "kind": "Widget", "metadata": map[string]any{"name": name}, "spec": spec}
}

// syncing runs s's CRD sync for the test.
func syncing(t *testing.T, s *Server) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.SyncCRDs(ctx, t.Logf); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	deadline := time.Now().Add(5 * time.Second)
	for {
		s.custom.mu.RLock()
		ready := s.custom.syncing && s.custom.synced > 0
		s.custom.mu.RUnlock()
		if ready || time.Now().After(deadline) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func condition(crd map[string]any, typ string) string {
	conds, _ := dig(crd, "status", "conditions").([]any)
	for _, c := range conds {
		if m := c.(map[string]any); m["type"] == typ {
			return fmt.Sprint(m["status"])
		}
	}
	return ""
}

func TestCRDCreateServesKind(t *testing.T) {
	s, h := testServer(t)
	syncing(t, s)
	crd := expect(t, do(t, h, http.MethodPost, crdsPath, widgetCRD()), 201, "")
	if condition(crd, "NamesAccepted") != "True" || condition(crd, "Established") != "True" {
		t.Fatalf("conditions: %v", dig(crd, "status"))
	}
	if fmt.Sprint(dig(crd, "status", "storedVersions")) != "[v1]" || dig(crd, "status", "acceptedNames", "singular") != "widget" ||
		dig(crd, "status", "acceptedNames", "listKind") != "WidgetList" {
		t.Fatalf("status: %v", dig(crd, "status"))
	}
	if fmt.Sprint(dig(crd, "metadata", "finalizers")) != "[customresourcecleanup.apiextensions.k8s.io]" {
		t.Fatalf("finalizers: %v", dig(crd, "metadata"))
	}
	g := expect(t, do(t, h, http.MethodGet, "/apis/example.com", nil), 200, "")
	if dig(g, "preferredVersion", "version") != "v1" || len(g["versions"].([]any)) != 2 {
		t.Fatalf("group: %v", g)
	}
	if apis := do(t, h, http.MethodGet, "/apis", nil).Body.String(); !strings.Contains(apis, `"name":"example.com"`) {
		t.Fatalf("/apis: %s", apis)
	}
	rl := expect(t, do(t, h, http.MethodGet, "/apis/example.com/v1beta1", nil), 200, "")
	var names []string
	for _, r := range rl["resources"].([]any) {
		m := r.(map[string]any)
		names = append(names, fmt.Sprint(m["name"], m["shortNames"], m["categories"]))
	}
	if strings.Join(names, ",") != "widgets[wd] [all],widgets/status<nil> <nil>,widgets/scale<nil> <nil>" {
		t.Fatalf("resources: %v", names)
	}
	doc := do(t, h, http.MethodGet, "/openapi/v3/apis/example.com/v1", nil).Body.String()
	if !strings.Contains(doc, `"com.example.v1.Widget"`) || !strings.Contains(doc, "/apis/example.com/v1/namespaces/{namespace}/widgets") {
		t.Fatalf("openapi: %s", doc)
	}
	if paths := do(t, h, http.MethodGet, "/openapi/v3", nil).Body.String(); !strings.Contains(paths, "apis/example.com/v1beta1") {
		t.Fatalf("openapi paths: %s", paths)
	}
}

func TestCustomResources(t *testing.T) {
	s, h := testServer(t)
	syncing(t, s)
	expect(t, do(t, h, http.MethodPost, crdsPath, widgetCRD()), 201, "")
	base := "/apis/example.com/v1/namespaces/default/widgets"
	rec := do(t, h, http.MethodPost, base, widget("a", map[string]any{"replicas": 2, "port": "http", "unknown": 1,
		"extra": map[string]any{"kept": true}, "selector": "app=a",
		"template": map[string]any{"apiVersion": "v1", "kind": "Pod", "metadata": map[string]any{"name": "p", "junk": 1}}}))
	w := expect(t, rec, 201, "")
	if !strings.Contains(strings.Join(rec.Header().Values("Warning"), ";"), `unknown field \"spec.unknown\"`) {
		t.Fatalf("warning: %q", rec.Header().Get("Warning"))
	}
	if dig(w, "spec", "size") != "small" || dig(w, "spec", "unknown") != nil || dig(w, "spec", "extra", "kept") != true ||
		dig(w, "spec", "port") != "http" || dig(w, "spec", "template", "metadata", "junk") != nil || dig(w, "metadata", "generation") != 1.0 {
		t.Fatalf("created: %v", w)
	}
	strict := widget("b", map[string]any{"nope": 1})
	expect(t, do(t, h, http.MethodPost, base+"?fieldValidation=Strict", strict), 400, metav1.StatusReasonBadRequest)
	bad := expect(t, do(t, h, http.MethodPost, base, widget("c", map[string]any{"replicas": -1, "size": "huge"})), 422, metav1.StatusReasonInvalid)
	if msg := fmt.Sprint(bad["message"]); !strings.Contains(msg, "spec.replicas") || !strings.Contains(msg, "spec.size") {
		t.Fatalf("invalid: %v", msg)
	}
	expect(t, do(t, h, http.MethodPost, base, widget("d", map[string]any{"ports": []any{
		map[string]any{"name": "x"}, map[string]any{"name": "x"}}})), 422, metav1.StatusReasonInvalid)
	// the other served version: the same object, its apiVersion rewritten
	old := expect(t, do(t, h, http.MethodGet, "/apis/example.com/v1beta1/namespaces/default/widgets/a", nil), 200, "")
	if old["apiVersion"] != "example.com/v1beta1" || dig(old, "spec", "replicas") != 2.0 {
		t.Fatalf("v1beta1: %v", old)
	}
	// patches: merge and JSON, not strategic
	p := expect(t, do(t, h, http.MethodPatch, base+"/a", `{"spec":{"size":"large"}}`, "Content-Type", "application/merge-patch+json"), 200, "")
	if dig(p, "spec", "size") != "large" || dig(p, "metadata", "generation") != 2.0 {
		t.Fatalf("merge patch: %v", p)
	}
	p = expect(t, do(t, h, http.MethodPatch, base+"/a", `[{"op":"replace","path":"/spec/replicas","value":3}]`, "Content-Type", "application/json-patch+json"), 200, "")
	if dig(p, "spec", "replicas") != 3.0 {
		t.Fatalf("json patch: %v", p)
	}
	expect(t, do(t, h, http.MethodPatch, base+"/a", `{"spec":{"size":"small"}}`, "Content-Type", "application/strategic-merge-patch+json"), 415, "")
	// status: only through /status, and no new generation
	p = expect(t, do(t, h, http.MethodPatch, base+"/a", `{"status":{"phase":"Ignored"}}`, "Content-Type", "application/merge-patch+json"), 200, "")
	if dig(p, "status") != nil {
		t.Fatalf("status through the object: %v", p)
	}
	p = expect(t, do(t, h, http.MethodPatch, base+"/a/status", `{"metadata":{"annotations":{"via":"status"}},"status":{"phase":"Ready","replicas":3}}`, "Content-Type", "application/merge-patch+json"), 200, "")
	if dig(p, "status", "phase") != "Ready" || dig(p, "metadata", "generation") != 3.0 || dig(p, "metadata", "annotations", "via") != nil {
		t.Fatalf("status: %v", p)
	}
	// scale
	sc := expect(t, do(t, h, http.MethodGet, base+"/a/scale", nil), 200, "")
	if dig(sc, "spec", "replicas") != 3.0 || dig(sc, "status", "replicas") != 3.0 || dig(sc, "status", "selector") != "app=a" {
		t.Fatalf("scale: %v", sc)
	}
	expect(t, do(t, h, http.MethodPatch, base+"/a/scale", `{"spec":{"replicas":5}}`, "Content-Type", "application/merge-patch+json"), 200, "")
	if g := expect(t, do(t, h, http.MethodGet, base+"/a", nil), 200, ""); dig(g, "spec", "replicas") != 5.0 || dig(g, "status", "phase") != "Ready" {
		t.Fatalf("scaled: %v", g)
	}
	// put keeps the status
	cur := expect(t, do(t, h, http.MethodGet, base+"/a", nil), 200, "")
	cur["spec"].(map[string]any)["replicas"] = 1
	delete(cur, "status")
	if put := expect(t, do(t, h, http.MethodPut, base+"/a", cur), 200, ""); dig(put, "status", "phase") != "Ready" || dig(put, "spec", "replicas") != 1.0 {
		t.Fatalf("put: %v", put)
	}
	// list, selectors, table
	expect(t, do(t, h, http.MethodPost, "/apis/example.com/v1beta1/namespaces/default/widgets",
		map[string]any{"apiVersion": "example.com/v1beta1", "kind": "Widget", "metadata": map[string]any{"name": "z"}}), 201, "")
	stored, _ := s.st.Get("/registry/example.com/widgets/default/z")
	if !strings.Contains(string(stored.Value), `"apiVersion":"example.com/v1"`) {
		t.Fatalf("stored at: %s", stored.Value)
	}
	l := expect(t, do(t, h, http.MethodGet, "/apis/example.com/v1/widgets?fieldSelector=spec.size%3Dlarge", nil), 200, "")
	if l["kind"] != "WidgetList" || len(l["items"].([]any)) != 1 {
		t.Fatalf("list: %v", l)
	}
	tbl := expect(t, do(t, h, http.MethodGet, base, nil, "Accept", "application/json;as=Table;g=meta.k8s.io;v=v1"), 200, "")
	var cols []string
	for _, c := range tbl["columnDefinitions"].([]any) {
		cols = append(cols, fmt.Sprint(c.(map[string]any)["name"]))
	}
	rows := tbl["rows"].([]any)
	if strings.Join(cols, ",") != "Name,Size,Replicas,Phase" || fmt.Sprint(rows[0].(map[string]any)["cells"]) != "[a large 1 Ready]" ||
		fmt.Sprint(rows[1].(map[string]any)["cells"]) != "[z <nil> <nil> <nil>]" || dig(rows[0].(map[string]any), "object", "metadata", "name") != "a" {
		t.Fatalf("table: %v %v", cols, rows)
	}
	// delete
	expect(t, do(t, h, http.MethodDelete, base+"/z", nil), 200, "")
	expect(t, do(t, h, http.MethodGet, base+"/z", nil), 404, metav1.StatusReasonNotFound)
}

func TestCustomResourceWatch(t *testing.T) {
	s, h := testServer(t)
	syncing(t, s)
	expect(t, do(t, h, http.MethodPost, crdsPath, widgetCRD()), 201, "")
	base := "/apis/example.com/v1/namespaces/default/widgets"
	w := expect(t, do(t, h, http.MethodPost, base, widget("a", nil)), 201, "")
	rv := dig(w, "metadata", "resourceVersion")
	expect(t, do(t, h, http.MethodPatch, base+"/a", `{"spec":{"replicas":1}}`, "Content-Type", "application/merge-patch+json"), 200, "")
	rec := do(t, h, http.MethodGet, fmt.Sprintf("%s?watch=1&resourceVersion=%v&timeoutSeconds=1&sendInitialEvents=false", base, rv), nil)
	if body := rec.Body.String(); !strings.Contains(body, `"type":"MODIFIED"`) || !strings.Contains(body, `"replicas":1`) {
		t.Fatalf("watch: %s", body)
	}
	rec = do(t, h, http.MethodGet, base+"?watch=1&sendInitialEvents=true&resourceVersionMatch=NotOlderThan&allowWatchBookmarks=true&timeoutSeconds=1", nil)
	if body := rec.Body.String(); !strings.Contains(body, `"type":"BOOKMARK"`) || !strings.Contains(body, `"kind":"Widget"`) {
		t.Fatalf("watch with initial events: %s", body)
	}
}

func TestClusterScopedCRD(t *testing.T) {
	s, h := testServer(t)
	syncing(t, s)
	crd := map[string]any{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition",
		"metadata": map[string]any{"name": "gadgets.example.com"},
		"spec": map[string]any{"group": "example.com", "scope": "Cluster",
			"names": map[string]any{"plural": "gadgets", "kind": "Gadget"},
			"versions": []any{map[string]any{"name": "v1", "served": true, "storage": true,
				"schema": map[string]any{"openAPIV3Schema": map[string]any{"type": "object", "x-kubernetes-preserve-unknown-fields": true}}}}}}
	expect(t, do(t, h, http.MethodPost, crdsPath, crd), 201, "")
	g := map[string]any{"apiVersion": "example.com/v1", "kind": "Gadget", "metadata": map[string]any{"name": "g"}, "anything": map[string]any{"goes": 1}}
	got := expect(t, do(t, h, http.MethodPost, "/apis/example.com/v1/gadgets", g), 201, "")
	if dig(got, "anything", "goes") != 1.0 || dig(got, "metadata", "generation") != 1.0 {
		t.Fatalf("gadget: %v", got)
	}
	tbl := expect(t, do(t, h, http.MethodGet, "/apis/example.com/v1/gadgets", nil, "Accept", "application/json;as=Table;g=meta.k8s.io;v=v1"), 200, "")
	if cols := tbl["columnDefinitions"].([]any); len(cols) != 2 || cols[1].(map[string]any)["name"] != "Age" {
		t.Fatalf("columns: %v", cols)
	}
	expect(t, do(t, h, http.MethodGet, "/apis/example.com/v1/namespaces/default/gadgets", nil), 404, metav1.StatusReasonNotFound)
}

func TestCRDDeleteRemovesObjects(t *testing.T) {
	s, h := testServer(t)
	syncing(t, s)
	expect(t, do(t, h, http.MethodPost, crdsPath, widgetCRD()), 201, "")
	expect(t, do(t, h, http.MethodPost, "/apis/example.com/v1/namespaces/default/widgets", widget("a", nil)), 201, "")
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces", map[string]any{"metadata": map[string]any{"name": "other"}}), 201, "")
	expect(t, do(t, h, http.MethodPost, "/apis/example.com/v1/namespaces/other/widgets", widget("b", nil)), 201, "")
	expect(t, do(t, h, http.MethodDelete, crdsPath+"/widgets.example.com?dryRun=All", nil), 200, "")
	expect(t, do(t, h, http.MethodGet, "/apis/example.com/v1/namespaces/default/widgets/a", nil), 200, "")
	expect(t, do(t, h, http.MethodDelete, crdsPath+"/widgets.example.com", nil), 200, "")
	page, err := s.st.List("/registry/example.com/", storeAll)
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("left: %v %v", page.Items, err)
	}
	expect(t, do(t, h, http.MethodGet, "/apis/example.com/v1/namespaces/default/widgets", nil), 404, metav1.StatusReasonNotFound)
	expect(t, do(t, h, http.MethodGet, "/apis/example.com/v1", nil), 404, metav1.StatusReasonNotFound)
	if apis := do(t, h, http.MethodGet, "/apis", nil).Body.String(); strings.Contains(apis, "example.com") {
		t.Fatalf("/apis: %s", apis)
	}
	expect(t, do(t, h, http.MethodGet, crdsPath+"/widgets.example.com", nil), 404, metav1.StatusReasonNotFound)
}

func TestNamespaceDeleteRemovesCustomResources(t *testing.T) {
	s, h := testServer(t)
	syncing(t, s)
	expect(t, do(t, h, http.MethodPost, crdsPath, widgetCRD()), 201, "")
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces", map[string]any{"metadata": map[string]any{"name": "gone"}}), 201, "")
	expect(t, do(t, h, http.MethodPost, "/apis/example.com/v1/namespaces/gone/widgets", widget("a", nil)), 201, "")
	expect(t, do(t, h, http.MethodDelete, "/api/v1/namespaces/gone", nil), 200, "")
	if page, _ := s.st.List("/registry/example.com/widgets/gone/", storeAll); len(page.Items) != 0 {
		t.Fatalf("left: %v", page.Items)
	}
}

// A CRD stored broken is skipped, and the others served; one that comes
// while the sync runs is followed.
func TestSyncCRDsSkipsBroken(t *testing.T) {
	s, h := testServer(t)
	if _, err := s.st.Create(crdPrefix+"broken.example.com", []byte("{")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.st.Create(crdPrefix+"odd.example.com", []byte(`{"spec":{"group":"example.com","versions":[{"name":"v1","served":true,
"additionalPrinterColumns":[{"name":"X","type":"string","jsonPath":"{{"}]}]},
"status":{"acceptedNames":{"plural":"odd","kind":"Odd"},"conditions":[{"type":"Established","status":"True"}]}}`)); err != nil {
		t.Fatal(err)
	}
	var logged []string
	var mu sync.Mutex
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		s.SyncCRDs(ctx, func(f string, a ...any) { mu.Lock(); logged = append(logged, fmt.Sprintf(f, a...)); mu.Unlock() })
		close(done)
	}()
	defer func() { cancel(); <-done }()
	expect(t, do(t, h, http.MethodPost, crdsPath, widgetCRD()), 201, "")
	expect(t, do(t, h, http.MethodGet, "/apis/example.com/v1/widgets", nil), 200, "")
	expect(t, do(t, h, http.MethodGet, "/apis/example.com/v1/odd", nil), 404, metav1.StatusReasonNotFound)
	mu.Lock()
	defer mu.Unlock()
	if all := strings.Join(logged, "\n"); !strings.Contains(all, "broken.example.com") || !strings.Contains(all, "odd.example.com") {
		t.Fatalf("logged: %s", all)
	}
}
