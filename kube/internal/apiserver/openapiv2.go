package apiserver

import (
	"net/http"
	"strings"

	openapi_v2 "github.com/google/gnostic-models/openapiv2"
	"google.golang.org/protobuf/proto"
)

// openAPIV2Protobuf is the protobuf form client-go's OpenAPISchema asks for.
const openAPIV2Protobuf = "application/com.github.proto-openapi.spec.v2@v1.0+protobuf"

// openAPIV2 is /openapi/v2: Swagger 2.0 without definitions yet. Clients
// that still read it must find it: Argo CD (its gitops-engine) builds its
// type parser from it and synced nothing while it answered 404. kubectl
// reads /openapi/v3.
func (s *Server) openAPIV2(w http.ResponseWriter, r *http.Request) {
	doc := &openapi_v2.Document{
		Swagger: "2.0",
		Info:    &openapi_v2.Info{Title: "Kubernetes", Version: s.gitVersion()},
		Paths:   &openapi_v2.Paths{},
	}
	if strings.Contains(r.Header.Get("Accept"), "protobuf") {
		b, err := proto.Marshal(doc)
		if err != nil {
			writeStatus(w, err)
			return
		}
		w.Header().Set("Content-Type", openAPIV2Protobuf)
		_, _ = w.Write(b)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"swagger": doc.Swagger,
		"info":    map[string]string{"title": doc.Info.Title, "version": doc.Info.Version},
		"paths":   map[string]any{},
	})
}
