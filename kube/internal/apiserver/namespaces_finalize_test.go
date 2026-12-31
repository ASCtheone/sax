package apiserver

import (
	"fmt"
	"net/http"
	"testing"
)

func TestNamespaceFinalize(t *testing.T) {
	_, h := testServer(t)
	if rec := do(t, h, http.MethodPost, "/api/v1/namespaces", map[string]any{"metadata": map[string]any{"name": "fin"}}); rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	finalizers := func() string {
		m := decode(t, do(t, h, http.MethodGet, "/api/v1/namespaces/fin", nil))
		return fmt.Sprint(m["spec"].(map[string]any)["finalizers"])
	}
	// a write to the namespace itself can't change its finalizers
	body := map[string]any{"metadata": map[string]any{"name": "fin"}, "spec": map[string]any{"finalizers": []string{"kubernetes", "example.com/held"}}}
	if rec := do(t, h, http.MethodPut, "/api/v1/namespaces/fin", body); rec.Code != http.StatusOK {
		t.Fatalf("update: %d %s", rec.Code, rec.Body)
	}
	if got := finalizers(); got != "[kubernetes]" {
		t.Fatalf("an update changed the finalizers: %s", got)
	}
	// the finalize subresource does, and keeps the rest
	rec := do(t, h, http.MethodPut, "/api/v1/namespaces/fin/finalize", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("finalize: %d %s", rec.Code, rec.Body)
	}
	if got := finalizers(); got != "[kubernetes example.com/held]" {
		t.Fatalf("finalize: %s", got)
	}
	m := decode(t, do(t, h, http.MethodGet, "/api/v1/namespaces/fin", nil))
	if m["metadata"].(map[string]any)["labels"].(map[string]any)["kubernetes.io/metadata.name"] != "fin" {
		t.Fatalf("finalize lost the name label: %v", m["metadata"])
	}
	if rec := do(t, h, http.MethodPost, "/api/v1/namespaces/fin/finalize", body); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST to finalize: %d", rec.Code)
	}
}
