package apiserver

import (
	"fmt"
	"net/http"
	"strings"
	"sync"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/kube-openapi/pkg/cached"
	openapihandler "k8s.io/kube-openapi/pkg/handler"
	"k8s.io/kube-openapi/pkg/handler3"
	"k8s.io/kube-openapi/pkg/spec3"
	"k8s.io/kube-openapi/pkg/validation/spec"
)

// openAPIServices serve /openapi/v2 and /openapi/v3 through kube-openapi's
// handlers, as kube-apiserver does: ETags, 304s, gzip and protobuf for
// v2; v3's discovery of hashed URLs and immutable documents. The
// documents are built when first asked for after the resources served
// change (a CRD comes, changes or goes), never on every request.
type openAPIServices struct {
	mu sync.Mutex
	v2 *openapihandler.OpenAPIService
	// v2Serve is the v2 handler, registered at /openapi/v2
	v2Serve http.Handler
	v2Key   string
	v3      *handler3.OpenAPIService
	// v3Keys is each group version's resources, by its v3 path
	v3Keys map[string]string
}

// openAPIKey is gv's path in /openapi/v3: api/v1, apis/GROUP/VERSION.
func openAPIKey(gv schema.GroupVersion) string {
	if gv.Group == "" {
		return "api/" + gv.Version
	}
	return "apis/" + gv.String()
}

// pathHandler captures what kube-openapi registers.
type pathHandler map[string]http.Handler

func (p pathHandler) Handle(path string, h http.Handler) { p[path] = h }

// openAPIState brings the services up to the resources served now.
func (s *Server) openAPIState() *openAPIServices {
	o := &s.openapi
	rs := s.allResources()
	byGV := map[string][]*resource{}
	for _, r := range rs {
		k := openAPIKey(r.gvk.GroupVersion())
		byGV[k] = append(byGV[k], r)
	}
	keys := map[string]string{}
	for k, grs := range byGV {
		keys[k] = resourcesKey(grs)
	}
	version := s.gitVersion()
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.v2 == nil {
		o.v2 = openapihandler.NewOpenAPIServiceLazy(cached.Static[*spec.Swagger](nil, ""))
		ph := pathHandler{}
		o.v2.RegisterOpenAPIVersionedService("/openapi/v2", ph)
		o.v2Serve = ph["/openapi/v2"]
		o.v3, o.v3Keys = handler3.NewOpenAPIService(), map[string]string{}
	}
	if key := resourcesKey(rs); key != o.v2Key {
		o.v2Key = key
		o.v2.UpdateSpecLazy(cached.Once(cached.Func(func() (*spec.Swagger, string, error) {
			sw, err := buildOpenAPIV2(rs, version)
			return sw, key, err
		})))
	}
	for k, key := range keys {
		if o.v3Keys[k] == key {
			continue
		}
		o.v3Keys[k] = key
		gv, grs := byGV[k][0].gvk.GroupVersion(), byGV[k]
		o.v3.UpdateGroupVersionLazy(k, cached.Once(cached.Func(func() (*spec3.OpenAPI, string, error) {
			doc, err := buildOpenAPIV3(gv, grs, version)
			return doc, key, err
		})))
	}
	for k := range o.v3Keys {
		if _, ok := keys[k]; !ok {
			delete(o.v3Keys, k)
			o.v3.DeleteGroupVersion(k)
		}
	}
	return o
}

// resourcesKey tells one set of resources from another: built-in ones
// never change, and a changed CRD's are new.
func resourcesKey(rs []*resource) string {
	var b strings.Builder
	for _, r := range rs {
		fmt.Fprintf(&b, "%p,", r)
	}
	return b.String()
}

// openAPIV2 is /openapi/v2: Swagger 2.0, every type's definition and
// every resource's paths. Argo CD (gitops-engine) and older clients read
// it; client-go asks for protobuf.
func (s *Server) openAPIV2(w http.ResponseWriter, r *http.Request) {
	s.openAPIState().v2Serve.ServeHTTP(w, r)
}

// openAPIPaths is /openapi/v3: where each group version's document is,
// with its hash.
func (s *Server) openAPIPaths(w http.ResponseWriter, r *http.Request) {
	s.openAPIState().v3.HandleDiscovery(w, r)
}

// openAPI is one group version's OpenAPI v3 document; with the hash
// discovery gave, cached as immutable.
func (s *Server) openAPI(w http.ResponseWriter, r *http.Request) {
	gv := requestGV(r)
	if !s.servesGV(gv) {
		writeStatus(w, apierrors.NewNotFound(schema.GroupResource{Group: gv.Group}, ""))
		return
	}
	s.openAPIState().v3.HandleGroupVersion(w, r)
}
