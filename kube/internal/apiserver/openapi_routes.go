package apiserver

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	restful "github.com/emicklei/go-restful/v3"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	apiendpoints "k8s.io/apiserver/pkg/endpoints"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	metricsv1beta1 "k8s.io/metrics/pkg/apis/metrics/v1beta1"
)

// openAPIScheme makes the Go types of the kinds sax k serves, for the
// samples OpenAPI's builders name their definitions by (lists, and the
// kinds of subresources).
var openAPIScheme = func() *runtime.Scheme {
	sch := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, apiextensionsv1.AddToScheme, metricsv1beta1.AddToScheme} {
		if err := add(sch); err != nil {
			panic(err)
		}
	}
	return sch
}()

// openAPIKind names a kind without a Go type its definition is made for:
// kube-openapi's builders name a sample by OpenAPICanonicalTypeName.
type openAPIKind struct{ gvk schema.GroupVersionKind }

func (k openAPIKind) OpenAPICanonicalTypeName() string { return openAPIName(k.gvk) }

// sampleFor is an object of kind gvk for a route, a stand-in without a Go
// type.
func sampleFor(gvk schema.GroupVersionKind) any {
	if obj, err := openAPIScheme.New(gvk); err == nil {
		return obj
	}
	return openAPIKind{gvk}
}

// routeSet builds the routes of one built-in resource as Kubernetes'
// installer does (k8s.io/apiserver's registerResourceHandlers), for
// kube-openapi's builders: the operations its verbs allow on the
// collection and on an object, and its subresources'.
type routeSet struct {
	ws  *restful.WebService
	res *resource
}

// routeSpec is one route.
type routeSpec struct {
	path, method string
	action       string // x-kubernetes-action
	op           string // the operation's verb, its id's start
	sub          string
	gvk          schema.GroupVersionKind
	sample, body any
	options      any // the query parameters' type
	connect      bool
}

// openAPIRoutes adds r's routes to ws.
func openAPIRoutes(ws *restful.WebService, r *resource) {
	rs := routeSet{ws: ws, res: r}
	for _, sp := range rs.specs() {
		ws.Route(rs.build(sp))
	}
}

func (rs routeSet) has(verb string) bool {
	v := verbs
	if rs.res.verbs != nil {
		v = rs.res.verbs
	}
	return slices.Contains(v, verb)
}

// specs is the resource's routes, in the installer's order.
func (rs routeSet) specs() []routeSpec {
	r := rs.res
	root := "/" + openAPIKey(r.gvk.GroupVersion()) + "/" + r.plural
	obj, list := sampleFor(r.gvk), sampleFor(r.gvk.GroupVersion().WithKind(r.gvk.Kind+"List"))
	status := &metav1.Status{}
	var out []routeSpec
	if r.namespaced && rs.has("list") {
		out = append(out, routeSpec{path: root, method: http.MethodGet, action: "list", op: "list", gvk: r.gvk, sample: list, options: &metav1.ListOptions{}})
	}
	if r.namespaced {
		root = "/" + openAPIKey(r.gvk.GroupVersion()) + "/namespaces/{namespace}/" + r.plural
	}
	add := func(verb string, sp routeSpec) {
		if rs.has(verb) {
			if sp.gvk.Empty() {
				sp.gvk = r.gvk
			}
			out = append(out, sp)
		}
	}
	item := root + "/{name}"
	add("list", routeSpec{path: root, method: http.MethodGet, action: "list", op: "list", sample: list, options: &metav1.ListOptions{}})
	add("create", routeSpec{path: root, method: http.MethodPost, action: "post", op: "create", sample: obj, body: obj, options: &metav1.CreateOptions{}})
	add("deletecollection", routeSpec{path: root, method: http.MethodDelete, action: "deletecollection", op: "deletecollection", sample: status, options: &metav1.ListOptions{}})
	add("get", routeSpec{path: item, method: http.MethodGet, action: "get", op: "read", sample: obj})
	add("update", routeSpec{path: item, method: http.MethodPut, action: "put", op: "replace", sample: obj, body: obj, options: &metav1.UpdateOptions{}})
	add("delete", routeSpec{path: item, method: http.MethodDelete, action: "delete", op: "delete", sample: deleted(r, obj, status), options: &metav1.DeleteOptions{}})
	add("patch", routeSpec{path: item, method: http.MethodPatch, action: "patch", op: "patch", sample: obj, body: &metav1.Patch{}, options: &metav1.PatchOptions{}})
	for _, sub := range r.subresources() {
		out = append(out, rs.subresource(item, sub, obj)...)
	}
	return out
}

// deleteReturnsObject are the kinds whose delete answers the object in
// Kubernetes' documents (their registries return the deleted object);
// the others answer a Status.
var deleteReturnsObject = map[schema.GroupKind]bool{
	{Kind: "Pod"}: true, {Kind: "PersistentVolumeClaim"}: true, {Kind: "PersistentVolume"}: true, {Kind: "Service"}: true,
	{Kind: "ServiceAccount"}: true, {Kind: "PodTemplate"}: true, {Kind: "ResourceQuota"}: true,
	{Group: "storage.k8s.io", Kind: "StorageClass"}: true, {Group: "storage.k8s.io", Kind: "CSIDriver"}: true,
	{Group: "storage.k8s.io", Kind: "CSINode"}: true, {Group: "storage.k8s.io", Kind: "VolumeAttachment"}: true,
	{Group: "storage.k8s.io", Kind: "VolumeAttributesClass"}: true,
	{Group: "resource.k8s.io", Kind: "DeviceClass"}:          true, {Group: "resource.k8s.io", Kind: "ResourceClaim"}: true,
	{Group: "resource.k8s.io", Kind: "ResourceClaimTemplate"}: true, {Group: "resource.k8s.io", Kind: "ResourceSlice"}: true,
	{Group: "resource.k8s.io", Kind: "DeviceTaintRule"}: true, {Group: "resource.k8s.io", Kind: "ResourcePoolStatusRequest"}: true,
}

// deleted is what a delete of r answers in its document.
func deleted(r *resource, obj, status any) any {
	if deleteReturnsObject[r.gvk.GroupKind()] {
		return obj
	}
	return status
}

// subresource is the routes of one of the resource's subresources.
func (rs routeSet) subresource(item, sub string, obj any) []routeSpec {
	path := item + "/" + sub
	readWrite := func(gvk schema.GroupVersionKind, sample any) []routeSpec {
		return []routeSpec{
			{path: path, method: http.MethodGet, action: "get", op: "read", sub: sub, gvk: gvk, sample: sample},
			{path: path, method: http.MethodPut, action: "put", op: "replace", sub: sub, gvk: gvk, sample: sample, body: sample, options: &metav1.UpdateOptions{}},
			{path: path, method: http.MethodPatch, action: "patch", op: "patch", sub: sub, gvk: gvk, sample: sample, body: &metav1.Patch{}, options: &metav1.PatchOptions{}},
		}
	}
	create := func(gvk schema.GroupVersionKind) []routeSpec {
		sample := sampleFor(gvk)
		return []routeSpec{{path: path, method: http.MethodPost, action: "post", op: "create", sub: sub, gvk: gvk, sample: sample, body: sample, options: &metav1.CreateOptions{}}}
	}
	connect := func(kind string, options any) []routeSpec {
		var out []routeSpec
		for _, m := range []string{http.MethodGet, http.MethodPost} {
			out = append(out, routeSpec{path: path, method: m, action: "connect", op: "connect", sub: sub, gvk: corev1.SchemeGroupVersion.WithKind(kind), sample: "", options: options, connect: true})
		}
		return out
	}
	switch sub {
	case "status":
		return readWrite(rs.res.gvk, obj)
	case "scale":
		return readWrite(autoscalingv1.SchemeGroupVersion.WithKind("Scale"), &autoscalingv1.Scale{})
	case "binding":
		return create(corev1.SchemeGroupVersion.WithKind("Binding"))
	case "eviction":
		return create(policyv1.SchemeGroupVersion.WithKind("Eviction"))
	case "log":
		return []routeSpec{{path: path, method: http.MethodGet, action: "get", op: "read", sub: sub, gvk: rs.res.gvk, sample: "", options: &corev1.PodLogOptions{}}}
	case "exec":
		return connect("PodExecOptions", &corev1.PodExecOptions{})
	case "attach":
		return connect("PodAttachOptions", &corev1.PodAttachOptions{})
	case "portforward":
		return connect("PodPortForwardOptions", &corev1.PodPortForwardOptions{})
	case "proxy":
		return rs.proxyRoutes(path)
	}
	if k, ok := rs.res.subKinds[sub]; ok && slices.Contains(k.Verbs, "create") {
		gvk := schema.GroupVersionKind{Group: k.Group, Version: k.Version, Kind: k.Kind}
		if gvk.Version == "" {
			gvk.Group, gvk.Version = rs.res.gvk.Group, rs.res.gvk.Version
		}
		return create(gvk)
	}
	return nil
}

// build makes a route as the installer does: its id, description, kind,
// action, parameters and responses.
func (rs routeSet) build(sp routeSpec) *restful.RouteBuilder {
	r := rs.res
	ns := ""
	if r.namespaced && strings.Contains(sp.path, "{namespace}") {
		ns = "Namespaced"
	}
	op := sp.op + ns + r.gvk.Kind + title(sp.sub)
	switch {
	case sp.connect && strings.HasSuffix(sp.path, "/{path}"):
		op = sp.op + title(strings.ToLower(sp.method)) + ns + r.gvk.Kind + title(sp.sub) + "WithPath"
	case sp.connect:
		op = sp.op + title(strings.ToLower(sp.method)) + ns + r.gvk.Kind + title(sp.sub)
	case r.namespaced && ns == "":
		op = sp.op + r.gvk.Kind + "ForAllNamespaces"
	}
	route := rs.ws.Method(sp.method).Path(sp.path).
		To(func(*restful.Request, *restful.Response) {}).
		Doc(describe(sp, r.gvk.Kind)).
		Operation(op).
		Metadata(apiendpoints.RouteMetaGVK, metav1.GroupVersionKind{Group: sp.gvk.Group, Version: sp.gvk.Version, Kind: sp.gvk.Kind}).
		Metadata(apiendpoints.RouteMetaAction, sp.action).
		Produces(rs.produces(sp)...).
		Returns(http.StatusOK, "OK", sp.sample).
		Writes(sp.sample)
	if !sp.connect {
		route.Param(rs.ws.QueryParameter("pretty", "If 'true', then the output is pretty printed. Defaults to 'false' unless the user-agent indicates a browser or command-line HTTP tool (curl and wget)."))
	}
	if strings.Contains(sp.path, "{namespace}") {
		route.Param(rs.ws.PathParameter("namespace", "object name and auth scope, such as for teams and projects").DataType("string"))
	}
	if strings.Contains(sp.path, "{name}") {
		route.Param(rs.ws.PathParameter("name", "name of the "+sp.gvk.Kind).DataType("string"))
	}
	if strings.HasSuffix(sp.path, "/{path}") {
		route.Param(rs.ws.PathParameter("path", "path to the resource").DataType("string"))
	}
	if sp.method == http.MethodPatch {
		route.Consumes(string(types.JSONPatchType), string(types.MergePatchType), string(types.StrategicMergePatchType), string(types.ApplyPatchType), string(types.ApplyCBORPatchType))
	} else {
		route.Consumes("*/*")
	}
	if sp.body != nil {
		route.Reads(sp.body)
	}
	if sp.options != nil {
		if err := apiendpoints.AddObjectParams(rs.ws, route, sp.options); err != nil {
			panic(fmt.Sprintf("openapi: %s's parameters: %v", sp.path, err)) // options that aren't pointers
		}
	}
	switch sp.action {
	case "post":
		route.Returns(http.StatusCreated, "Created", sp.sample).Returns(http.StatusAccepted, "Accepted", sp.sample)
	case "put", "patch": // an apply patch creates
		route.Returns(http.StatusCreated, "Created", sp.sample)
	case "delete":
		route.Reads(&metav1.DeleteOptions{}).ParameterNamed("body").Required(false)
		route.Returns(http.StatusAccepted, "Accepted", sp.sample)
	}
	return route
}

func (rs routeSet) produces(sp routeSpec) []string {
	switch {
	case sp.connect:
		return []string{"*/*"}
	case sp.sub == "log":
		return []string{"text/plain", runtime.ContentTypeJSON, runtime.ContentTypeYAML, runtime.ContentTypeProtobuf, runtime.ContentTypeCBOR}
	case sp.action == "list":
		return []string{runtime.ContentTypeJSON, runtime.ContentTypeYAML, runtime.ContentTypeProtobuf, runtime.ContentTypeCBOR,
			"application/json;stream=watch", "application/vnd.kubernetes.protobuf;stream=watch", "application/cbor-seq"}
	}
	return []string{runtime.ContentTypeJSON, runtime.ContentTypeYAML, runtime.ContentTypeProtobuf, runtime.ContentTypeCBOR}
}

// describe is an operation's description, in the installer's words.
func describe(sp routeSpec, kind string) string {
	of := ""
	if sp.sub != "" {
		of = " " + sp.sub + " of"
	}
	switch sp.op {
	case "list":
		return "list or watch objects of kind " + kind
	case "create", "delete":
		return sp.op + of + apiendpoints.GetArticleForNoun(kind, " ") + kind
	case "read", "replace":
		return sp.op + of + " the specified " + kind
	case "patch":
		return "partially update" + of + " the specified " + kind
	case "deletecollection":
		return "delete collection of " + kind
	case "connect":
		return "connect " + sp.method + " requests to " + sp.sub + " of " + kind
	}
	return sp.op + " " + kind
}

// title capitalizes s's first letter: status, Status.
func title(s string) string {
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// proxyRoutes are a proxy subresource's routes: every proxy method, to
// NAME/proxy and to NAME/proxy/{path}.
func (rs routeSet) proxyRoutes(path string) []routeSpec {
	kind := proxyOptionsKind(rs.res.groupResource())
	var out []routeSpec
	for _, p := range []string{path, path + "/{path}"} {
		for _, m := range proxyMethods {
			var options any
			switch {
			case strings.HasSuffix(p, "/{path}"):
				// the path is the route's
			case kind == "PodProxyOptions":
				options = &corev1.PodProxyOptions{}
			case kind == "ServiceProxyOptions":
				options = &corev1.ServiceProxyOptions{}
			default:
				options = &corev1.NodeProxyOptions{}
			}
			out = append(out, routeSpec{path: p, method: m, action: "connect", op: "connect", sub: "proxy",
				gvk: corev1.SchemeGroupVersion.WithKind(kind), sample: "", options: options, connect: true})
		}
	}
	return out
}
