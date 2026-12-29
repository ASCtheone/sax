package apiserver

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func schemaGR() schema.GroupResource { return schema.GroupResource{} }

// apiVersions is /api: the core group's versions.
func (s *Server) apiVersions(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, &metav1.APIVersions{
		TypeMeta:                   metav1.TypeMeta{Kind: "APIVersions"},
		Versions:                   []string{"v1"},
		ServerAddressByClientCIDRs: []metav1.ServerAddressByClientCIDR{{ClientCIDR: "0.0.0.0/0", ServerAddress: r.Host}},
	})
}

// groupList is /apis: no groups beyond the core one yet.
func (s *Server) groupList(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, &metav1.APIGroupList{
		TypeMeta: metav1.TypeMeta{Kind: "APIGroupList", APIVersion: "v1"},
		Groups:   []metav1.APIGroup{},
	})
}

// resourceList is /api/v1: the resources kubectl maps kinds and short
// names to.
func (s *Server) resourceList(w http.ResponseWriter, _ *http.Request) {
	list := &metav1.APIResourceList{TypeMeta: metav1.TypeMeta{Kind: "APIResourceList", APIVersion: "v1"}, GroupVersion: "v1"}
	for _, r := range s.order {
		list.APIResources = append(list.APIResources, metav1.APIResource{
			Name: r.plural, SingularName: r.singular, Namespaced: r.namespaced, Kind: r.gvk.Kind,
			Verbs: verbs, ShortNames: r.shortNames,
		})
	}
	writeJSON(w, http.StatusOK, list)
}

// openAPIPaths is /openapi/v3: where each group version's document is.
func (s *Server) openAPIPaths(w http.ResponseWriter, _ *http.Request) {
	sum := sha256.Sum256(s.openAPIDoc())
	writeJSON(w, http.StatusOK, map[string]any{"paths": map[string]any{
		"api/v1": map[string]string{"serverRelativeURL": "/openapi/v3/api/v1?hash=" + hex.EncodeToString(sum[:8])},
	}})
}

func (s *Server) openAPIv1(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(s.openAPIDoc())
}

// openAPIDoc is core/v1's OpenAPI v3 document, as far as kubectl reads
// it: each resource's create operation, its kind and its fieldValidation
// parameter, which tells kubectl the server validates fields itself.
func (s *Server) openAPIDoc() []byte {
	paths := map[string]any{}
	for _, r := range s.order {
		path := "/api/v1/" + r.plural
		if r.namespaced {
			path = "/api/v1/namespaces/{namespace}/" + r.plural
		}
		var params []map[string]any
		for _, p := range []string{"dryRun", "fieldManager", "fieldValidation", "pretty"} {
			params = append(params, map[string]any{"name": p, "in": "query", "schema": map[string]string{"type": "string"}, "uniqueItems": true})
		}
		op := func(id, action, code string) map[string]any {
			return map[string]any{
				"operationId":                     id + "CoreV1" + r.gvk.Kind,
				"parameters":                      params,
				"x-kubernetes-action":             action,
				"x-kubernetes-group-version-kind": map[string]string{"group": r.gvk.Group, "version": r.gvk.Version, "kind": r.gvk.Kind},
				"responses":                       map[string]any{code: map[string]string{"description": "OK"}},
			}
		}
		// kubectl looks for fieldValidation on the patch operation
		paths[path] = map[string]any{"post": op("create", "post", "201")}
		paths[path+"/{name}"] = map[string]any{"patch": op("patch", "patch", "200")}
	}
	return mustJSON(map[string]any{
		"openapi": "3.0.0",
		"info":    map[string]string{"title": "Kubernetes", "version": s.gitVersion()},
		"paths":   paths,
	})
}
