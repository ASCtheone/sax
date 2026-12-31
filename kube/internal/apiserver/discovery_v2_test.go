package apiserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	apidiscoveryv2 "k8s.io/api/apidiscovery/v2"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
)

func TestAggregatedDiscovery(t *testing.T) {
	s, h := surfaceServer(t)
	syncing(t, s)
	expect(t, do(t, h, http.MethodPost, crdsPath, widgetCRD()), 201, "")
	waitFor(t, func() bool { return s.custom.servesGV(schema.GroupVersion{Group: "example.com", Version: "v1"}) })

	// count the per-version requests a legacy client would make
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	dc, err := discovery.NewDiscoveryClientForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	groups, resources, err := dc.ServerGroupsAndResources()
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	for _, p := range paths {
		if strings.Count(p, "/") > 2 && !strings.HasPrefix(p, "/version") {
			t.Errorf("a legacy request %s: the client didn't get aggregated discovery", p)
		}
	}
	mu.Unlock()
	byGV := map[string][]string{}
	for _, rl := range resources {
		for _, r := range rl.APIResources {
			byGV[rl.GroupVersion] = append(byGV[rl.GroupVersion], r.Name)
		}
	}
	for gv, want := range map[string]string{"v1": "pods", "storage.k8s.io/v1": "volumeattachments", "resource.k8s.io/v1": "resourceslices",
		"apiregistration.k8s.io/v1": "apiservices", "example.com/v1": "widgets", "example.com/v1beta1": "widgets/status",
		"certificates.k8s.io/v1": "certificatesigningrequests/approval", "apps/v1": "deployments/scale"} {
		if !contains(byGV[gv], want) {
			t.Errorf("%s: %v lacks %s", gv, byGV[gv], want)
		}
	}
	if groups[0].Name != "" || groups[1].Name != "apiregistration.k8s.io" || groups[2].Name != "apps" {
		t.Errorf("group order %s %s %s", groups[0].Name, groups[1].Name, groups[2].Name)
	}
	for _, g := range groups {
		if g.Name == "autoscaling" && g.PreferredVersion.Version != "v2" {
			t.Errorf("autoscaling prefers %v", g.PreferredVersion)
		}
		if g.Name == "example.com" && g.PreferredVersion.Version != "v1" {
			t.Errorf("example.com prefers %v", g.PreferredVersion)
		}
	}
}

func TestAggregatedDiscoveryDocument(t *testing.T) {
	_, h := surfaceServer(t)
	rec := do(t, h, http.MethodGet, "/apis", nil, "Accept", aggregatedDiscoveryType+",application/json")
	if ct := rec.Header().Get("Content-Type"); ct != aggregatedDiscoveryType {
		t.Fatalf("content type %q", ct)
	}
	m := decode(t, rec)
	if m["kind"] != "APIGroupDiscoveryList" || m["apiVersion"] != "apidiscovery.k8s.io/v2" {
		t.Fatalf("%v", m["kind"])
	}
	var apps map[string]any
	for _, g := range m["items"].([]any) {
		if dig(g.(map[string]any), "metadata", "name") == "apps" {
			apps = g.(map[string]any)
		}
	}
	v := apps["versions"].([]any)[0].(map[string]any)
	if v["version"] != "v1" || v["freshness"] != string(apidiscoveryv2.DiscoveryFreshnessCurrent) {
		t.Fatalf("apps %v", v)
	}
	var dep map[string]any
	for _, r := range v["resources"].([]any) {
		if r.(map[string]any)["resource"] == "deployments" {
			dep = r.(map[string]any)
		}
	}
	if len(dep["verbs"].([]any)) != 8 || dep["verbs"].([]any)[2] != "deletecollection" || dep["scope"] != "Namespaced" || dep["singularResource"] != "deployment" ||
		dig(dep, "responseKind", "kind") != "Deployment" {
		t.Fatalf("deployments %v", dep)
	}
	scale := dep["subresources"].([]any)[1].(map[string]any)
	if scale["subresource"] != "scale" || dig(scale, "responseKind", "group") != "autoscaling" || dig(scale, "responseKind", "kind") != "Scale" {
		t.Fatalf("scale %v", scale)
	}
	// the same document again: not modified
	etag := rec.Header().Get("ETag")
	if again := do(t, h, http.MethodGet, "/apis", nil, "Accept", aggregatedDiscoveryType, "If-None-Match", etag); again.Code != http.StatusNotModified {
		t.Fatalf("If-None-Match: %d", again.Code)
	}
	core := decode(t, do(t, h, http.MethodGet, "/api", nil, "Accept", aggregatedDiscoveryType))
	if items := core["items"].([]any); len(items) != 1 || dig(items[0].(map[string]any), "metadata", "name") != nil {
		t.Fatalf("/api %v", core)
	}
	// legacy discovery stays: a client asking for JSON first gets it
	for _, accept := range []string{"", "application/json", "application/json, " + aggregatedDiscoveryType} {
		if m := decode(t, do(t, h, http.MethodGet, "/apis", nil, "Accept", accept)); m["kind"] != "APIGroupList" {
			t.Fatalf("Accept %q: %v", accept, m["kind"])
		}
	}
	if m := decode(t, do(t, h, http.MethodGet, "/api", nil)); m["kind"] != "APIVersions" {
		t.Fatalf("/api %v", m["kind"])
	}
	// with a trailing slash too (kubectl proxy, the discovery e2e test)
	for path, kind := range map[string]string{"/api/": "APIVersions", "/apis/": "APIGroupList", "/apis/apps/": "APIGroup"} {
		if m := decode(t, do(t, h, http.MethodGet, path, nil)); m["kind"] != kind {
			t.Errorf("%s: %v, want %s", path, m["kind"], kind)
		}
	}
}
