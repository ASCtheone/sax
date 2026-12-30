package apiserver

import (
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/asc/sax/kube/internal/store"
)

func TestBackup(t *testing.T) {
	_, h := testServer(t)
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces/default/configmaps", cm("app", map[string]string{"a": "1"})), 201, "")
	get := func(org ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, BackupPath, nil)
		if org != nil {
			r.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{{Subject: pkix.Name{CommonName: "x", Organization: org}}}}}
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}
	if rec := get(); rec.Code != http.StatusForbidden {
		t.Fatalf("no certificate: %d", rec.Code)
	}
	if rec := get("system:nodes"); rec.Code != http.StatusForbidden {
		t.Fatalf("a node: %d", rec.Code)
	}
	rec := get(adminGroup)
	if rec.Code != 200 || rec.Header().Get("X-Sax-Revision") == "" {
		t.Fatalf("admin: %d %v", rec.Code, rec.Header())
	}
	file := filepath.Join(t.TempDir(), "backup.db")
	if err := os.WriteFile(file, rec.Body.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if rev, err := store.Check(file); err != nil || rev == 0 {
		t.Fatalf("check %d %v", rev, err)
	}
	if rec := do(t, h, http.MethodPost, BackupPath, nil); rec.Code == 200 {
		t.Fatal("POST backed up")
	}
}
