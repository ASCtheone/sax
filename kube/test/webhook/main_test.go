package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
)

func post(t *testing.T, h http.HandlerFunc, body string) (*httptest.ResponseRecorder, *admissionv1.AdmissionResponse) {
	t.Helper()
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
	var rev admissionv1.AdmissionReview
	_ = json.Unmarshal(rec.Body.Bytes(), &rev)
	return rec, rev.Response
}

func reviewOf(labels string) string {
	return `{"apiVersion":"admission.k8s.io/v1","kind":"AdmissionReview","request":{"uid":"u1","operation":"CREATE",` +
		`"object":{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"a"` + labels + `}}}}`
}

func TestValidate(t *testing.T) {
	if _, r := post(t, review(validate), reviewOf(`,"labels":{"deny":"true"}`)); r == nil || r.Allowed || r.UID != "u1" || r.Result.Code != 403 {
		t.Fatalf("deny: %+v", r)
	}
	if _, r := post(t, review(validate), reviewOf("")); r == nil || !r.Allowed {
		t.Fatalf("allow: %+v", r)
	}
	if rec, _ := post(t, review(validate), "{}"); rec.Code != http.StatusBadRequest {
		t.Fatalf("no request: %d", rec.Code)
	}
	bad := `{"request":{"uid":"u","object":{"metadata":"x"}}}`
	if rec, _ := post(t, review(validate), bad); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad object: %d", rec.Code)
	}
}

func TestMutate(t *testing.T) {
	for labels, want := range map[string]string{"": `"/metadata/labels"`, `,"labels":{"a":"b"}`: `"/metadata/labels/admitted"`} {
		_, r := post(t, review(mutate), reviewOf(labels))
		if r == nil || !r.Allowed || *r.PatchType != admissionv1.PatchTypeJSONPatch || !strings.Contains(string(r.Patch), want) {
			t.Fatalf("mutate %q: %+v", labels, r)
		}
	}
}

func TestHandler(t *testing.T) {
	rec := httptest.NewRecorder()
	handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Body.String() != "ok" {
		t.Fatalf("healthz: %q", rec.Body.String())
	}
	rec = httptest.NewRecorder()
	handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/validate", strings.NewReader(reviewOf(""))))
	if !strings.Contains(rec.Body.String(), `"allowed":true`) {
		t.Fatalf("validate: %s", rec.Body.String())
	}
}
