package apiserver

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"

	autoscalingv1 "k8s.io/api/autoscaling/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func schemaGR() schema.GroupResource { return schema.GroupResource{} }

// subresourceVerbs are what status and scale take.
var subresourceVerbs = metav1.Verbs{"get", "patch", "update"}

// apiVersions is /api: the core group's versions.
func (s *Server) apiVersions(w http.ResponseWriter, r *http.Request) {
	if wantsAggregated(r) {
		s.serveAggregated(w, r, true)
		return
	}
	writeJSON(w, http.StatusOK, &metav1.APIVersions{
		TypeMeta:                   metav1.TypeMeta{Kind: "APIVersions"},
		Versions:                   []string{"v1"},
		ServerAddressByClientCIDRs: []metav1.ServerAddressByClientCIDR{{ClientCIDR: "0.0.0.0/0", ServerAddress: r.Host}},
	})
}

// apiGroups is the groups beyond the core one, each with its versions,
// the first preferred.
func (s *Server) apiGroups() []metav1.APIGroup {
	var groups []metav1.APIGroup
	at := map[string]int{}
	for _, gv := range s.allGroupVersions() {
		v := metav1.GroupVersionForDiscovery{GroupVersion: gv.String(), Version: gv.Version}
		i, ok := at[gv.Group]
		if !ok {
			at[gv.Group], i = len(groups), len(groups)
			groups = append(groups, metav1.APIGroup{Name: gv.Group, PreferredVersion: v})
		}
		groups[i].Versions = append(groups[i].Versions, v)
	}
	return groups
}

// groupList is /apis: the groups beyond the core one.
func (s *Server) groupList(w http.ResponseWriter, r *http.Request) {
	if wantsAggregated(r) {
		s.serveAggregated(w, r, false)
		return
	}
	list := &metav1.APIGroupList{TypeMeta: metav1.TypeMeta{Kind: "APIGroupList", APIVersion: "v1"}, Groups: []metav1.APIGroup{}}
	list.Groups = append(list.Groups, s.apiGroups()...)
	writeJSON(w, http.StatusOK, list)
}

// group is /apis/GROUP.
func (s *Server) group(w http.ResponseWriter, r *http.Request) {
	for _, g := range s.apiGroups() {
		if g.Name == r.PathValue("group") {
			g.TypeMeta = metav1.TypeMeta{Kind: "APIGroup", APIVersion: "v1"}
			writeJSON(w, http.StatusOK, &g)
			return
		}
	}
	writeStatus(w, apierrors.NewNotFound(schema.GroupResource{Group: r.PathValue("group")}, ""))
}

// requestGV is the group version a discovery path names: /api/v1 or
// /apis/GROUP/VERSION.
func requestGV(r *http.Request) schema.GroupVersion {
	if r.PathValue("version") == "" {
		return corev1.SchemeGroupVersion
	}
	return schema.GroupVersion{Group: r.PathValue("group"), Version: r.PathValue("version")}
}

// resourceList is /api/v1 and /apis/GROUP/VERSION: the resources kubectl
// maps kinds and short names to, with their subresources.
func (s *Server) resourceList(w http.ResponseWriter, r *http.Request) {
	gv := requestGV(r)
	if !s.servesGV(gv) {
		writeStatus(w, apierrors.NewNotFound(schema.GroupResource{Group: gv.Group}, ""))
		return
	}
	list := &metav1.APIResourceList{TypeMeta: metav1.TypeMeta{Kind: "APIResourceList", APIVersion: "v1"}, GroupVersion: gv.String()}
	for _, res := range s.allResources() {
		if res.gvk.GroupVersion() != gv {
			continue
		}
		list.APIResources = append(list.APIResources, metav1.APIResource{
			Name: res.plural, SingularName: res.singular, Namespaced: res.namespaced, Kind: res.gvk.Kind,
			Verbs: res.discoveryVerbs(), ShortNames: res.shortNames, Categories: res.categories,
		})
		for _, sub := range res.subresources() {
			list.APIResources = append(list.APIResources, res.subresourceInfo(sub))
		}
	}
	writeJSON(w, http.StatusOK, list)
}

// subresourceInfo is res's subresource sub as discovery lists it: its
// kind (Group and Version set when another group's) and verbs.
func (res *resource) subresourceInfo(sub string) metav1.APIResource {
	ar := metav1.APIResource{Name: res.plural + "/" + sub, Namespaced: res.namespaced, Kind: res.gvk.Kind, Verbs: subresourceVerbs}
	if k, ok := res.subKinds[sub]; ok {
		ar.Group, ar.Version, ar.Kind, ar.Verbs = k.Group, k.Version, k.Kind, k.Verbs
	}
	switch sub {
	case "binding":
		ar.Kind, ar.Verbs = "Binding", metav1.Verbs{"create"}
	case "eviction":
		ar.Group, ar.Version, ar.Kind, ar.Verbs = policyv1.GroupName, "v1", "Eviction", metav1.Verbs{"create"}
	case "attach":
		ar.Kind, ar.Verbs = "PodAttachOptions", metav1.Verbs{"create", "get"}
	case "portforward":
		ar.Kind, ar.Verbs = "PodPortForwardOptions", metav1.Verbs{"create", "get"}
	case "exec":
		ar.Kind, ar.Verbs = "PodExecOptions", metav1.Verbs{"create", "get"}
	case "log":
		ar.Kind, ar.Verbs = "Pod", metav1.Verbs{"get"}
	case "scale":
		ar.Group, ar.Version, ar.Kind = autoscalingv1.GroupName, "v1", "Scale"
	}
	return ar
}

// openAPIKey is gv's path in /openapi/v3: api/v1, apis/GROUP/VERSION.
func openAPIKey(gv schema.GroupVersion) string {
	if gv.Group == "" {
		return "api/" + gv.Version
	}
	return "apis/" + gv.String()
}

// openAPIPaths is /openapi/v3: where each group version's document is.
func (s *Server) openAPIPaths(w http.ResponseWriter, _ *http.Request) {
	paths := map[string]any{}
	for _, gv := range append([]schema.GroupVersion{corev1.SchemeGroupVersion}, s.allGroupVersions()...) {
		sum := sha256.Sum256(s.openAPIDoc(gv))
		paths[openAPIKey(gv)] = map[string]string{"serverRelativeURL": "/openapi/v3/" + openAPIKey(gv) + "?hash=" + hex.EncodeToString(sum[:8])}
	}
	writeJSON(w, http.StatusOK, map[string]any{"paths": paths})
}

// openAPI is one group version's document.
func (s *Server) openAPI(w http.ResponseWriter, r *http.Request) {
	gv := requestGV(r)
	if !s.servesGV(gv) {
		writeStatus(w, apierrors.NewNotFound(schema.GroupResource{Group: gv.Group}, ""))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(s.openAPIDoc(gv))
}

// openAPIDoc is gv's OpenAPI v3 document, as far as kubectl reads it:
// each resource's create and patch operations, their kind and the
// fieldValidation parameter, which tells kubectl the server validates
// fields itself.
func (s *Server) openAPIDoc(gv schema.GroupVersion) []byte {
	paths, schemas := map[string]any{}, map[string]any{}
	for _, r := range s.allResources() {
		if r.gvk.GroupVersion() != gv {
			continue
		}
		path := "/" + openAPIKey(gv) + "/" + r.plural
		if r.namespaced {
			path = "/" + openAPIKey(gv) + "/namespaces/{namespace}/" + r.plural
		}
		var params []map[string]any
		for _, p := range []string{"dryRun", "fieldManager", "fieldValidation", "pretty"} {
			params = append(params, map[string]any{"name": p, "in": "query", "schema": map[string]string{"type": "string"}, "uniqueItems": true})
		}
		op := func(id, action, code string) map[string]any {
			return map[string]any{
				"operationId":                     id + r.gvk.Kind,
				"parameters":                      params,
				"x-kubernetes-action":             action,
				"x-kubernetes-group-version-kind": map[string]string{"group": r.gvk.Group, "version": r.gvk.Version, "kind": r.gvk.Kind},
				"responses":                       map[string]any{code: map[string]string{"description": "OK"}},
			}
		}
		// kubectl looks for fieldValidation on the patch operation
		paths[path] = map[string]any{"post": op("create", "post", "201")}
		paths[path+"/{name}"] = map[string]any{"patch": op("patch", "patch", "200")}
		if r.custom != nil && r.custom.openAPI != nil {
			schemas[openAPIName(r.gvk)] = r.custom.openAPI
		}
	}
	doc := map[string]any{
		"openapi": "3.0.0",
		"info":    map[string]string{"title": "Kubernetes", "version": s.gitVersion()},
		"paths":   paths,
	}
	if len(schemas) > 0 { // CRDs' schemas, for kubectl explain
		doc["components"] = map[string]any{"schemas": schemas}
	}
	return mustJSON(doc)
}
