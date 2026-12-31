package dashboard

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	metricsfake "k8s.io/metrics/pkg/client/clientset/versioned/fake"
)

const testToken = "0123456789abcdef0123456789abcdef"

var (
	testNow    = time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	gvrGadgets = schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "gadgets"}
)

type rig struct {
	s       *Server
	kube    *fake.Clientset
	dyn     *dynfake.FakeDynamicClient
	metrics *metricsfake.Clientset
}

// newRig is a server on fake clients holding objs (typed) and dyn
// (unstructured: CRDs, custom objects, and objects to delete).
func newRig(t *testing.T, objs []runtime.Object, dyn ...runtime.Object) *rig {
	t.Helper()
	kube := fake.NewSimpleClientset(objs...)
	d := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		gvrCRDs: "CustomResourceDefinitionList", gvrGadgets: "GadgetList", gvrPods: "PodList",
	}, dyn...)
	m := metricsfake.NewSimpleClientset()
	s, err := New(Clients{Kube: kube, Dynamic: d, Metrics: m}, Options{Token: testToken, Now: func() time.Time { return testNow },
		Flush: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	return &rig{s: s, kube: kube, dyn: d, metrics: m}
}

// do sends a request with the token's bearer header (none for auth == false).
func (r *rig) do(t *testing.T, method, path, body string, auth bool, hdr ...string) *httptest.ResponseRecorder {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rd)
	if auth {
		req.Header.Set("Authorization", "Bearer "+testToken)
	}
	if method == http.MethodPost {
		req.Header.Set(ActionHeader, "1")
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		if hdr[i+1] == "" {
			req.Header.Del(hdr[i])
		} else {
			req.Header.Set(hdr[i], hdr[i+1])
		}
	}
	rec := httptest.NewRecorder()
	r.s.Handler().ServeHTTP(rec, req)
	return rec
}

func (r *rig) get(t *testing.T, path string, v any) {
	t.Helper()
	rec := r.do(t, http.MethodGet, path, "", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
		t.Fatalf("GET %s: %v: %s", path, err, rec.Body)
	}
}

func unstr(gvk schema.GroupVersionKind, ns, name string, fields map[string]any) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{}}
	for k, v := range fields {
		u.Object[k] = v
	}
	u.SetGroupVersionKind(gvk)
	u.SetNamespace(ns)
	u.SetName(name)
	return u
}
