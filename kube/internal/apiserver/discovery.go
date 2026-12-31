package apiserver

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"slices"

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
	writeJSON(w, http.StatusOK, &metav1.APIVersions{
		TypeMeta:                   metav1.TypeMeta{Kind: "APIVersions"},
		Versions:                   []string{"v1"},
		ServerAddressByClientCIDRs: []metav1.ServerAddressByClientCIDR{{ClientCIDR: "0.0.0.0/0", ServerAddress: r.Host}},
	})
}

// apiGroup is gv's group with its versions in gvs, the first preferred.
func apiGroup(gv schema.GroupVersion, gvs []schema.GroupVersion) metav1.APIGroup {
	g := metav1.APIGroup{TypeMeta: metav1.TypeMeta{Kind: "APIGroup", APIVersion: "v1"}, Name: gv.Group}
	for _, o := range gvs {
		if o.Group == gv.Group {
			g.Versions = append(g.Versions, metav1.GroupVersionForDiscovery{GroupVersion: o.String(), Version: o.Version})
		}
	}
	g.PreferredVersion = g.Versions[0]
	return g
}

// groupList is /apis: the groups beyond the core one.
func (s *Server) groupList(w http.ResponseWriter, _ *http.Request) {
	list := &metav1.APIGroupList{TypeMeta: metav1.TypeMeta{Kind: "APIGroupList", APIVersion: "v1"}, Groups: []metav1.APIGroup{}}
	for i, gv := range s.groupVersions {
		if slices.ContainsFunc(s.groupVersions[:i], func(o schema.GroupVersion) bool { return o.Group == gv.Group }) {
			continue // listed with its first version
		}
		g := apiGroup(gv, s.groupVersions)
		g.TypeMeta = metav1.TypeMeta{}
		list.Groups = append(list.Groups, g)
	}
	writeJSON(w, http.StatusOK, list)
}

// group is /apis/GROUP.
func (s *Server) group(w http.ResponseWriter, r *http.Request) {
	for _, gv := range s.groupVersions {
		if gv.Group == r.PathValue("group") {
			g := apiGroup(gv, s.groupVersions)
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
	if s.byGV[gv] == nil {
		writeStatus(w, apierrors.NewNotFound(schema.GroupResource{Group: gv.Group}, ""))
		return
	}
	list := &metav1.APIResourceList{TypeMeta: metav1.TypeMeta{Kind: "APIResourceList", APIVersion: "v1"}, GroupVersion: gv.String()}
	for _, res := range s.order {
		if res.gvk.GroupVersion() != gv {
			continue
		}
		v := verbs
		if res.verbs != nil {
			v = res.verbs
		}
		list.APIResources = append(list.APIResources, metav1.APIResource{
			Name: res.plural, SingularName: res.singular, Namespaced: res.namespaced, Kind: res.gvk.Kind,
			Verbs: v, ShortNames: res.shortNames, Categories: res.categories,
		})
		for _, sub := range res.subresources() {
			ar := metav1.APIResource{Name: res.plural + "/" + sub, Namespaced: res.namespaced, Kind: res.gvk.Kind, Verbs: subresourceVerbs}
			if k, ok := res.subKinds[sub]; ok {
				ar.Group, ar.Version, ar.Kind, ar.Verbs = k.Group, k.Version, k.Kind, k.Verbs
			}
			if sub == "binding" {
				ar.Kind, ar.Verbs = "Binding", metav1.Verbs{"create"}
			}
			if sub == "eviction" {
				ar.Group, ar.Version, ar.Kind, ar.Verbs = policyv1.GroupName, "v1", "Eviction", metav1.Verbs{"create"}
			}
			if sub == "attach" {
				ar.Kind, ar.Verbs = "PodAttachOptions", metav1.Verbs{"create", "get"}
			}
			if sub == "portforward" {
				ar.Kind, ar.Verbs = "PodPortForwardOptions", metav1.Verbs{"create", "get"}
			}
			if sub == "exec" {
				ar.Kind, ar.Verbs = "PodExecOptions", metav1.Verbs{"create", "get"}
			}
			if sub == "log" {
				ar.Kind, ar.Verbs = "Pod", metav1.Verbs{"get"}
			}
			if sub == "scale" {
				ar.Group, ar.Version, ar.Kind = autoscalingv1.GroupName, "v1", "Scale"
			}
			list.APIResources = append(list.APIResources, ar)
		}
	}
	writeJSON(w, http.StatusOK, list)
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
	for _, gv := range append([]schema.GroupVersion{corev1.SchemeGroupVersion}, s.groupVersions...) {
		sum := sha256.Sum256(s.openAPIDoc(gv))
		paths[openAPIKey(gv)] = map[string]string{"serverRelativeURL": "/openapi/v3/" + openAPIKey(gv) + "?hash=" + hex.EncodeToString(sum[:8])}
	}
	writeJSON(w, http.StatusOK, map[string]any{"paths": paths})
}

// openAPI is one group version's document.
func (s *Server) openAPI(w http.ResponseWriter, r *http.Request) {
	gv := requestGV(r)
	if s.byGV[gv] == nil {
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
	paths := map[string]any{}
	for _, r := range s.order {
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
	}
	return mustJSON(map[string]any{
		"openapi": "3.0.0",
		"info":    map[string]string{"title": "Kubernetes", "version": s.gitVersion()},
		"paths":   paths,
	})
}
