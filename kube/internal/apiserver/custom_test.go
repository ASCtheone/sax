package apiserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// thingsSchema: spec.n, an integer from 0, spec.color defaulting to red.
const thingsSchema = `{"type":"object","properties":{"spec":{"type":"object","properties":{
"n":{"type":"integer","minimum":0},"color":{"type":"string","default":"red"}}},
"status":{"type":"object","properties":{"n":{"type":"integer"}}}}}`

// withThings serves example.com/v1 Things, a kind without a Go type, on
// s: what a CRD makes, by hand.
func withThings(t *testing.T, s *Server) {
	t.Helper()
	var props apiextensionsv1.JSONSchemaProps
	if err := json.Unmarshal([]byte(thingsSchema), &props); err != nil {
		t.Fatal(err)
	}
	sch, err := compileSchema(&apiextensionsv1.CustomResourceValidation{OpenAPIV3Schema: &props})
	if err != nil {
		t.Fatal(err)
	}
	ck := &customKind{crd: "things.example.com", storage: "v1", schema: sch}
	r := &resource{gvk: schema.GroupVersionKind{Group: "example.com", Version: "v1", Kind: "Thing"},
		plural: "things", singular: "thing", namespaced: true, newObj: newUnstructured,
		validName: apivalidation.NameIsDNSSubdomain, prepare: func(runtime.Object, runtime.Object) {},
		validate: ck.validate, hasSpec: true, status: true, custom: ck, noAge: true}
	if err := setColumns(r, []apiextensionsv1.CustomResourceColumnDefinition{{Name: "N", Type: "integer", JSONPath: ".spec.n"}}); err != nil {
		t.Fatal(err)
	}
	r.scale = customScaler(&apiextensionsv1.CustomResourceSubresourceScale{SpecReplicasPath: ".spec.n", StatusReplicasPath: ".status.n"})
	s.custom.set(ck.crd, []*resource{r}, 1)
}

func thing(name string, spec map[string]any) map[string]any {
	return map[string]any{"apiVersion": "example.com/v1", "kind": "Thing", "metadata": map[string]any{"name": name}, "spec": spec}
}

// Objects without a Go type go through the same paths as the others:
// decoded, pruned, defaulted and validated by their schema.
func TestUnstructuredObjects(t *testing.T) {
	s, h := testServer(t)
	withThings(t, s)
	base := "/apis/example.com/v1/namespaces/default/things"
	got := expect(t, do(t, h, http.MethodPost, base, thing("a", map[string]any{"n": 1, "x": 2})), 201, "")
	if dig(got, "spec", "color") != "red" || dig(got, "spec", "x") != nil || dig(got, "metadata", "generation") != 1.0 {
		t.Fatalf("created: %v", got)
	}
	expect(t, do(t, h, http.MethodPost, base+"?fieldValidation=Strict", thing("b", map[string]any{"x": 2})), 400, metav1.StatusReasonBadRequest)
	expect(t, do(t, h, http.MethodPost, base+"?fieldValidation=Strict", `{"apiVersion":"example.com/v1","kind":"Thing","metadata":{"name":"b"},"spec":{},"spec":{}}`),
		400, metav1.StatusReasonBadRequest)
	expect(t, do(t, h, http.MethodPost, base, "[]"), 400, metav1.StatusReasonBadRequest)
	expect(t, do(t, h, http.MethodPost, base, `{"apiVersion":"example.com/v1","kind":"Thing","metadata":{"name":1}}`), 400, metav1.StatusReasonBadRequest)
	expect(t, do(t, h, http.MethodPost, base, thing("c", map[string]any{"n": -1})), 422, metav1.StatusReasonInvalid)
	expect(t, do(t, h, http.MethodPost, base, map[string]any{"apiVersion": "example.com/v2", "kind": "Thing"}), 400, metav1.StatusReasonBadRequest)
	expect(t, do(t, h, http.MethodPatch, base+"/a", `{"spec":{"n":2}}`, "Content-Type", "application/strategic-merge-patch+json"), 415, "")
	p := expect(t, do(t, h, http.MethodPatch, base+"/a", `{"spec":{"n":2}}`, "Content-Type", "application/merge-patch+json"), 200, "")
	if dig(p, "spec", "n") != 2.0 || dig(p, "metadata", "generation") != 2.0 {
		t.Fatalf("patched: %v", p)
	}
	p = expect(t, do(t, h, http.MethodPatch, base+"/a", `{"metadata":{"labels":{"a":"b"}}}`, "Content-Type", "application/merge-patch+json"), 200, "")
	if dig(p, "metadata", "generation") != 2.0 {
		t.Fatalf("metadata changes no generation: %v", p)
	}
	expect(t, do(t, h, http.MethodPut, base+"/a/scale", map[string]any{"spec": map[string]any{"replicas": 7}}), 200, "")
	tbl := expect(t, do(t, h, http.MethodGet, base+"/a", nil, "Accept", "application/json;as=Table;g=meta.k8s.io;v=v1"), 200, "")
	if fmt.Sprint(tbl["rows"].([]any)[0].(map[string]any)["cells"]) != "[a 7]" || len(tbl["columnDefinitions"].([]any)) != 2 {
		t.Fatalf("table: %v", tbl)
	}
	tbl = expect(t, do(t, h, http.MethodGet, base+"?includeObject=Object", nil, "Accept", "application/json;as=Table;g=meta.k8s.io;v=v1"), 200, "")
	if dig(tbl["rows"].([]any)[0].(map[string]any), "object", "kind") != "Thing" {
		t.Fatalf("table with objects: %v", tbl)
	}
	if kv, _ := s.st.Get("/registry/example.com/things/default/a"); !strings.Contains(string(kv.Value), `"n":7`) {
		t.Fatalf("stored: %s", kv.Value)
	}
}

func TestJSONCell(t *testing.T) {
	for _, tc := range []struct {
		typ  string
		v    any
		want any
	}{
		{"integer", int64(3), int64(3)}, {"integer", 3.0, int64(3)}, {"integer", "x", nil},
		{"number", int64(2), 2.0}, {"number", 2.5, 2.5}, {"boolean", true, true}, {"boolean", "y", nil},
		{"date", "nope", nil}, {"date", 1, nil},
	} {
		if got := jsonCell(tc.typ, tc.v); got != tc.want {
			t.Errorf("jsonCell(%s, %v) = %v, want %v", tc.typ, tc.v, got, tc.want)
		}
	}
	if got := jsonCell("date", time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)); got != "60m" {
		t.Errorf("date: %v", got)
	}
}
