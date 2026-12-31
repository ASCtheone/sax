package apiserver

import (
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
	case "finalize":
		ar.Verbs = metav1.Verbs{"update"}
	case "proxy":
		ar.Kind, ar.Verbs = proxyOptionsKind(res.groupResource()), metav1.Verbs{"create", "delete", "get", "patch", "update"}
	case "scale":
		ar.Group, ar.Version, ar.Kind = autoscalingv1.GroupName, "v1", "Scale"
	}
	return ar
}
