package apiserver

import (
	"net/http"
	"testing"

	openapi_v2 "github.com/google/gnostic-models/openapiv2"
	"google.golang.org/protobuf/proto"
)

// /openapi/v2 answers as client-go's OpenAPISchema reads it (protobuf),
// and in JSON.
func TestOpenAPIV2(t *testing.T) {
	_, h := testServer(t)
	rec := do(t, h, http.MethodGet, "/openapi/v2", nil, "Accept", openAPIV2Protobuf)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != openAPIV2Protobuf {
		t.Fatalf("%d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	doc := &openapi_v2.Document{}
	if err := proto.Unmarshal(rec.Body.Bytes(), doc); err != nil || doc.Swagger != "2.0" || doc.Info.GetTitle() != "Kubernetes" {
		t.Fatalf("%v %v", doc, err)
	}
	m := expect(t, do(t, h, http.MethodGet, "/openapi/v2", nil), 200, "")
	if m["swagger"] != "2.0" || m["paths"] == nil {
		t.Fatalf("json %v", m)
	}
}
