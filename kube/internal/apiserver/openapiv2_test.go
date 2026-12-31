package apiserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
)

// /openapi/v2 answers as client-go's OpenAPISchema reads it (protobuf,
// typed as Kubernetes types it), and in JSON.
func TestOpenAPIV2(t *testing.T) {
	_, h := testServer(t)
	srv := httptest.NewServer(h)
	defer srv.Close()
	doc, err := discovery.NewDiscoveryClientForConfigOrDie(&rest.Config{Host: srv.URL}).OpenAPISchema()
	if err != nil || doc.Swagger != "2.0" || doc.Info.GetTitle() != "Kubernetes" {
		t.Fatalf("%v %v", doc, err)
	}
	m := expect(t, do(t, h, http.MethodGet, "/openapi/v2", nil), 200, "")
	if m["swagger"] != "2.0" || m["paths"] == nil {
		t.Fatalf("json %v", m)
	}
}
