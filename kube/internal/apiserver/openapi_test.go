package apiserver

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/openapi3"
	"k8s.io/client-go/rest"
	explainv2 "k8s.io/kubectl/pkg/explain/v2"
)

// openAPIServer is a test server over HTTP, for client-go's clients.
func openAPIServer(t *testing.T) (*Server, http.Handler, *discovery.DiscoveryClient) {
	t.Helper()
	s, h := testServer(t)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return s, h, discovery.NewDiscoveryClientForConfigOrDie(&rest.Config{Host: srv.URL})
}

// TestOpenAPIV2 is /openapi/v2: definitions of the built-in kinds, and
// each resource's paths with their kind, action and parameters.
func TestOpenAPIV2(t *testing.T) {
	_, h := testServer(t)
	doc := expect(t, do(t, h, http.MethodGet, "/openapi/v2", nil), 200, "")
	if doc["swagger"] != "2.0" || dig(doc, "info", "title") != "Kubernetes" {
		t.Fatalf("head %v %v", doc["swagger"], doc["info"])
	}
	defs := doc["definitions"].(map[string]any)
	for _, name := range []string{"io.k8s.api.core.v1.Pod", "io.k8s.api.core.v1.PodSpec", "io.k8s.api.apps.v1.Deployment",
		"io.k8s.api.autoscaling.v1.Scale", "io.k8s.apimachinery.pkg.apis.meta.v1.ObjectMeta", "io.k8s.api.policy.v1.Eviction",
		"io.k8s.api.authentication.v1.TokenRequest", "io.k8s.metrics.pkg.apis.metrics.v1beta1.NodeMetrics"} {
		if defs[name] == nil {
			t.Errorf("no definition %s", name)
		}
	}
	if !strings.Contains(fmtJSON(dig(defs, "io.k8s.api.core.v1.Pod", "x-kubernetes-group-version-kind")), `"kind":"Pod"`) {
		t.Errorf("Pod's kind: %v", defs["io.k8s.api.core.v1.Pod"])
	}
	paths := doc["paths"].(map[string]any)
	for _, c := range []struct{ path, method, id, action, kind string }{
		{"/api/v1/namespaces/{namespace}/pods", "get", "listCoreV1NamespacedPod", "list", "Pod"},
		{"/api/v1/pods", "get", "listCoreV1PodForAllNamespaces", "list", "Pod"},
		{"/api/v1/namespaces/{namespace}/pods/{name}", "patch", "patchCoreV1NamespacedPod", "patch", "Pod"},
		{"/api/v1/namespaces/{namespace}/pods/{name}/status", "put", "replaceCoreV1NamespacedPodStatus", "put", "Pod"},
		{"/api/v1/namespaces/{namespace}/pods/{name}/exec", "post", "connectCoreV1PostNamespacedPodExec", "connect", "PodExecOptions"},
		{"/api/v1/namespaces/{namespace}/pods/{name}/log", "get", "readCoreV1NamespacedPodLog", "get", "Pod"},
		{"/api/v1/namespaces/{namespace}/pods/{name}/eviction", "post", "createCoreV1NamespacedPodEviction", "post", "Eviction"},
		{"/api/v1/namespaces/{namespace}/serviceaccounts/{name}/token", "post", "createCoreV1NamespacedServiceAccountToken", "post", "TokenRequest"},
		{"/api/v1/nodes/{name}", "delete", "deleteCoreV1Node", "delete", "Node"},
		{"/apis/apps/v1/namespaces/{namespace}/deployments/{name}/scale", "patch", "patchAppsV1NamespacedDeploymentScale", "patch", "Scale"},
		{"/apis/apps/v1/namespaces/{namespace}/deployments", "post", "createAppsV1NamespacedDeployment", "post", "Deployment"},
		{"/apis/authorization.k8s.io/v1/selfsubjectaccessreviews", "post", "createAuthorizationV1SelfSubjectAccessReview", "post", "SelfSubjectAccessReview"},
		{"/apis/metrics.k8s.io/v1beta1/nodes", "get", "listMetricsV1beta1NodeMetrics", "list", "NodeMetrics"},
	} {
		op, _ := dig(paths, c.path, c.method).(map[string]any)
		if op == nil || op["operationId"] != c.id || op["x-kubernetes-action"] != c.action || dig(op, "x-kubernetes-group-version-kind", "kind") != c.kind {
			t.Errorf("%s %s: %v", c.method, c.path, op)
		}
	}
	// what a kind's verbs don't allow isn't there (sax k serves no
	// deletecollection)
	if dig(paths, "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews", "get") != nil || dig(paths, "/apis/metrics.k8s.io/v1beta1/nodes/{name}", "delete") != nil ||
		dig(paths, "/apis/apps/v1/namespaces/{namespace}/deployments", "delete") != nil {
		t.Error("operations the verbs don't allow")
	}
	if !strings.Contains(fmtJSON(dig(paths, "/api/v1/namespaces/{namespace}/pods/{name}", "patch", "parameters")), `"fieldValidation"`) {
		t.Error("patch without fieldValidation")
	}
	if dig(doc, "securityDefinitions", "BearerToken", "type") != "apiKey" {
		t.Errorf("security %v", doc["securityDefinitions"])
	}
}

// TestOpenAPIV2Caching: an ETag that a request repeats answers 304, gzip
// when asked for, and client-go's protobuf.
func TestOpenAPIV2Caching(t *testing.T) {
	_, h, dc := openAPIServer(t)
	rec := do(t, h, http.MethodGet, "/openapi/v2", nil)
	etag := rec.Header().Get("Etag")
	if rec.Code != 200 || etag == "" || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("%d %v", rec.Code, rec.Header())
	}
	if rec := do(t, h, http.MethodGet, "/openapi/v2", nil, "If-None-Match", etag); rec.Code != http.StatusNotModified {
		t.Fatalf("If-None-Match: %d", rec.Code)
	}
	rec = do(t, h, http.MethodGet, "/openapi/v2", nil, "Accept-Encoding", "gzip")
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("gzip: %v", rec.Header())
	}
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(zr); !json.Valid(b) {
		t.Fatal("gzipped body isn't JSON")
	}
	doc, err := dc.OpenAPISchema()
	if err != nil || doc.Swagger != "2.0" {
		t.Fatalf("%v %v", doc.GetSwagger(), err)
	}
	found := false
	for _, d := range doc.GetDefinitions().GetAdditionalProperties() {
		found = found || d.GetName() == "io.k8s.api.apps.v1.Deployment"
	}
	if !found || len(doc.GetPaths().GetPath()) == 0 {
		t.Fatalf("protobuf: %d definitions, %d paths", len(doc.GetDefinitions().GetAdditionalProperties()), len(doc.GetPaths().GetPath()))
	}
}

// TestOpenAPIV2CRDs: a CRD's kinds join /openapi/v2 as it is made, with
// its schema and the x-kubernetes extensions, and leave as it goes.
func TestOpenAPIV2CRDs(t *testing.T) {
	s, h := testServer(t)
	syncing(t, s)
	before := do(t, h, http.MethodGet, "/openapi/v2", nil).Header().Get("Etag")
	expect(t, do(t, h, http.MethodPost, crdsPath, widgetCRD()), 201, "")
	eventually(t, func() bool { return do(t, h, http.MethodGet, "/apis/example.com/v1", nil).Code == 200 })
	rec := do(t, h, http.MethodGet, "/openapi/v2", nil)
	doc := expect(t, rec, 200, "")
	if rec.Header().Get("Etag") == before {
		t.Error("the ETag didn't change")
	}
	defs := doc["definitions"].(map[string]any)
	w, _ := defs["com.example.v1.Widget"].(map[string]any)
	if w == nil || defs["com.example.v1.WidgetList"] == nil || defs["com.example.v1beta1.Widget"] == nil || defs["io.k8s.api.core.v1.Pod"] == nil {
		t.Fatalf("definitions: no Widget, WidgetList, v1beta1 Widget or Pod")
	}
	if dig(w, "properties", "spec", "properties", "port", "x-kubernetes-int-or-string") != true ||
		dig(w, "properties", "metadata", "$ref") != "#/definitions/io.k8s.apimachinery.pkg.apis.meta.v1.ObjectMeta" {
		t.Errorf("Widget %s", fmtJSON(w))
	}
	paths := doc["paths"].(map[string]any)
	if dig(paths, "/apis/example.com/v1/namespaces/{namespace}/widgets/{name}/scale", "get", "operationId") != "readExampleComV1NamespacedWidgetScale" ||
		dig(paths, "/apis/example.com/v1/widgets", "get", "operationId") != "listExampleComV1WidgetForAllNamespaces" {
		t.Errorf("paths: %v", dig(paths, "/apis/example.com/v1/namespaces/{namespace}/widgets/{name}/scale"))
	}
	expect(t, do(t, h, http.MethodDelete, crdsPath+"/widgets.example.com", nil), 200, "")
	eventually(t, func() bool { return do(t, h, http.MethodGet, "/apis/example.com/v1", nil).Code == 404 })
	doc = expect(t, do(t, h, http.MethodGet, "/openapi/v2", nil), 200, "")
	if doc["definitions"].(map[string]any)["com.example.v1.Widget"] != nil || dig(doc, "paths", "/apis/example.com/v1/widgets") != nil {
		t.Error("the deleted CRD is still in /openapi/v2")
	}
}

// TestOpenAPIV3: discovery lists every group version with its hash; a
// document asked for by it is immutable, by an old hash redirected.
func TestOpenAPIV3(t *testing.T) {
	s, h, dc := openAPIServer(t)
	syncing(t, s)
	disc := expect(t, do(t, h, http.MethodGet, "/openapi/v3", nil), 200, "")
	for _, gv := range []string{"api/v1", "apis/apps/v1", "apis/batch/v1", "apis/apiextensions.k8s.io/v1", "apis/metrics.k8s.io/v1beta1"} {
		u, _ := dig(disc, "paths", gv, "serverRelativeURL").(string)
		if !strings.HasPrefix(u, "/openapi/v3/"+gv+"?hash=") {
			t.Errorf("%s: %q", gv, u)
		}
	}
	u := dig(disc, "paths", "apis/apps/v1", "serverRelativeURL").(string)
	rec := do(t, h, http.MethodGet, u, nil)
	if rec.Code != 200 || !strings.Contains(rec.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("%d %v", rec.Code, rec.Header())
	}
	apps := decode(t, rec)
	if dig(apps, "components", "schemas", "io.k8s.api.apps.v1.Deployment", "description") == nil ||
		dig(apps, "paths", "/apis/apps/v1/namespaces/{namespace}/deployments/{name}", "patch", "x-kubernetes-group-version-kind", "group") != "apps" {
		t.Fatal("apps/v1 has no Deployment")
	}
	if dig(apps, "components", "schemas", "io.k8s.api.core.v1.Namespace") != nil {
		t.Error("apps/v1 carries core/v1's Namespace")
	}
	if rec := do(t, h, http.MethodGet, "/openapi/v3/apis/apps/v1?hash=0", nil); rec.Code != http.StatusMovedPermanently {
		t.Errorf("old hash: %d", rec.Code)
	}
	expect(t, do(t, h, http.MethodGet, "/openapi/v3/apis/nothing/v1", nil), 404, "")

	// a CRD's group versions come and go
	expect(t, do(t, h, http.MethodPost, crdsPath, widgetCRD()), 201, "")
	eventually(t, func() bool { return do(t, h, http.MethodGet, "/apis/example.com/v1", nil).Code == 200 })
	root := openapi3.NewRoot(dc.OpenAPIV3())
	gvs, err := root.GroupVersions()
	if err != nil {
		t.Fatal(err)
	}
	if !containsGV(gvs, schema.GroupVersion{Group: "example.com", Version: "v1beta1"}) || !containsGV(gvs, schema.GroupVersion{Version: "v1"}) {
		t.Fatalf("group versions %v", gvs)
	}
	doc, err := root.GVSpec(schema.GroupVersion{Group: "example.com", Version: "v1"})
	if err != nil || doc.Components.Schemas["com.example.v1.Widget"] == nil || doc.Paths.Paths["/apis/example.com/v1/namespaces/{namespace}/widgets"] == nil {
		t.Fatalf("Widget's doc: %v", err)
	}
	core, err := root.GVSpec(schema.GroupVersion{Version: "v1"})
	if err != nil || core.Components.Schemas["io.k8s.api.core.v1.Pod"] == nil {
		t.Fatalf("core/v1 %v", err)
	}
	expect(t, do(t, h, http.MethodDelete, crdsPath+"/widgets.example.com", nil), 200, "")
	eventually(t, func() bool { return do(t, h, http.MethodGet, "/apis/example.com/v1", nil).Code == 404 })
	if d := do(t, h, http.MethodGet, "/openapi/v3", nil).Body.String(); strings.Contains(d, "example.com") {
		t.Fatalf("deleted CRD in %s", d)
	}
}

func containsGV(gvs []schema.GroupVersion, gv schema.GroupVersion) bool {
	for _, g := range gvs {
		if g == gv {
			return true
		}
	}
	return false
}

// TestOpenAPIExplain: kubectl explain reads the v3 documents, for a
// built-in kind's nested field and a CRD's.
func TestOpenAPIExplain(t *testing.T) {
	s, h, dc := openAPIServer(t)
	syncing(t, s)
	expect(t, do(t, h, http.MethodPost, crdsPath, widgetCRD()), 201, "")
	eventually(t, func() bool { return do(t, h, http.MethodGet, "/apis/example.com/v1", nil).Code == 200 })
	for _, c := range []struct {
		gvr    schema.GroupVersionResource
		fields []string
		want   []string
	}{
		{schema.GroupVersionResource{Version: "v1", Resource: "pods"}, []string{"spec", "containers"},
			[]string{"KIND:       Pod", "FIELD: containers <[]Container>", "imagePullPolicy\t<string>"}},
		{schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "widgets"}, []string{"spec"},
			[]string{"KIND:       Widget", "replicas\t<integer>", "size\t<string>"}},
	} {
		var out bytes.Buffer
		if err := explainv2.PrintModelDescription(c.fields, &out, dc.OpenAPIV3(), c.gvr, false, 0, "plaintext"); err != nil {
			t.Fatalf("%v: %v", c.gvr, err)
		}
		for _, w := range c.want {
			if !strings.Contains(out.String(), w) {
				t.Errorf("%v: no %q in\n%s", c.gvr, w, out.String())
			}
		}
	}
}

func fmtJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
