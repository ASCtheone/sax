package apiserver

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	apidiscoveryv2 "k8s.io/api/apidiscovery/v2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/version"
)

// Aggregated discovery (apidiscovery.k8s.io/v2), as kube-apiserver serves
// it on /api and /apis to a client that asks for it (kubectl and
// client-go do, since 1.30): every group, version and resource in one
// response, instead of one request per group version.

// aggregatedDiscoveryType is the response's media type.
const aggregatedDiscoveryType = "application/json;g=apidiscovery.k8s.io;v=v2;as=APIGroupDiscoveryList"

// wantsAggregated is whether r asks for aggregated discovery in JSON,
// before any legacy answer it would also take.
func wantsAggregated(r *http.Request) bool {
	for _, accept := range r.Header.Values("Accept") {
		for _, part := range splitAccept(accept) {
			if part["g"] == apidiscoveryv2.SchemeGroupVersion.Group && part["v"] == apidiscoveryv2.SchemeGroupVersion.Version &&
				part["as"] == "APIGroupDiscoveryList" && (part["type"] == mediaJSON || part["type"] == "*/*") {
				return true
			}
			if part["as"] == "" && part["g"] == "" {
				return false // a plain type comes first: the legacy answer
			}
		}
	}
	return false
}

// serveAggregated answers /api (core) or /apis with the groups' discovery.
func (s *Server) serveAggregated(w http.ResponseWriter, r *http.Request, core bool) {
	list := &apidiscoveryv2.APIGroupDiscoveryList{
		TypeMeta: metav1.TypeMeta{Kind: "APIGroupDiscoveryList", APIVersion: apidiscoveryv2.SchemeGroupVersion.String()},
		Items:    []apidiscoveryv2.APIGroupDiscovery{},
	}
	if core {
		list.Items = append(list.Items, s.groupDiscovery("", []schema.GroupVersion{corev1.SchemeGroupVersion}))
	} else {
		for _, g := range s.discoveryGroups() {
			list.Items = append(list.Items, s.groupDiscovery(g.name, g.versions))
		}
	}
	b, err := json.Marshal(list)
	if err != nil {
		writeStatus(w, apierrors.NewInternalError(err))
		return
	}
	sum := sha256.Sum256(b)
	etag := `"` + hex.EncodeToString(sum[:]) + `"`
	w.Header().Set("Vary", "Accept")
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", aggregatedDiscoveryType)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(append(b, '\n'))
}

// discoveryGroup is a group and its versions, the preferred first.
type discoveryGroup struct {
	name     string
	versions []schema.GroupVersion
	priority int32
}

// discoveryGroups are the groups beyond the core one, in the
// aggregator's order: by their APIServices' group priority, highest
// first, then by name; each group's versions by version priority, then
// as Kubernetes orders versions (v2 > v1 > v1beta1).
func (s *Server) discoveryGroups() []discoveryGroup {
	custom := map[schema.GroupVersion]bool{}
	for _, gv := range s.custom.groupVersions() {
		custom[gv] = s.byGV[gv] == nil
	}
	var groups []discoveryGroup
	at := map[string]int{}
	for _, gv := range s.allGroupVersions() {
		i, ok := at[gv.Group]
		if !ok {
			at[gv.Group], i = len(groups), len(groups)
			groups = append(groups, discoveryGroup{name: gv.Group})
		}
		g := &groups[i]
		g.versions = append(g.versions, gv)
		if p, _ := apiServicePriority(gv, custom[gv]); p > g.priority {
			g.priority = p
		}
	}
	for i := range groups {
		slices.SortStableFunc(groups[i].versions, func(a, b schema.GroupVersion) int {
			_, pa := apiServicePriority(a, custom[a])
			_, pb := apiServicePriority(b, custom[b])
			if pa != pb {
				return int(pb - pa)
			}
			return -version.CompareKubeAwareVersionStrings(a.Version, b.Version)
		})
	}
	slices.SortStableFunc(groups, func(a, b discoveryGroup) int {
		if a.priority != b.priority {
			return int(b.priority - a.priority)
		}
		return strings.Compare(a.name, b.name)
	})
	return groups
}

// groupDiscovery is a group's versions and their resources.
func (s *Server) groupDiscovery(name string, gvs []schema.GroupVersion) apidiscoveryv2.APIGroupDiscovery {
	g := apidiscoveryv2.APIGroupDiscovery{ObjectMeta: metav1.ObjectMeta{Name: name}}
	for _, gv := range gvs {
		v := apidiscoveryv2.APIVersionDiscovery{Version: gv.Version, Freshness: apidiscoveryv2.DiscoveryFreshnessCurrent,
			Resources: []apidiscoveryv2.APIResourceDiscovery{}}
		for _, res := range s.allResources() {
			if res.gvk.GroupVersion() == gv {
				v.Resources = append(v.Resources, resourceDiscovery(res))
			}
		}
		slices.SortFunc(v.Resources, func(a, b apidiscoveryv2.APIResourceDiscovery) int { return strings.Compare(a.Resource, b.Resource) })
		g.Versions = append(g.Versions, v)
	}
	return g
}

func resourceDiscovery(res *resource) apidiscoveryv2.APIResourceDiscovery {
	scope := apidiscoveryv2.ScopeCluster
	if res.namespaced {
		scope = apidiscoveryv2.ScopeNamespace
	}
	d := apidiscoveryv2.APIResourceDiscovery{
		Resource: res.plural, Scope: scope, SingularResource: res.singular, Verbs: res.discoveryVerbs(),
		ShortNames: res.shortNames, Categories: res.categories,
		ResponseKind: &metav1.GroupVersionKind{Group: res.gvk.Group, Version: res.gvk.Version, Kind: res.gvk.Kind},
	}
	for _, sub := range res.subresources() {
		ar := res.subresourceInfo(sub)
		kind := metav1.GroupVersionKind{Group: res.gvk.Group, Version: res.gvk.Version, Kind: ar.Kind}
		if ar.Version != "" {
			kind.Group, kind.Version = ar.Group, ar.Version
		}
		d.Subresources = append(d.Subresources, apidiscoveryv2.APISubresourceDiscovery{
			Subresource: sub, ResponseKind: &kind, Verbs: ar.Verbs})
	}
	return d
}
