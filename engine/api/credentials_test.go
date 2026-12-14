package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/asc/sax/engine/errs"
)

type fakeCreds struct {
	fakeBackend
	ref string
	got CredentialsRequest
	err error
}

func (f *fakeCreds) SetNetworkCredentials(_ context.Context, ref string, req CredentialsRequest) (CredentialsResponse, error) {
	f.ref, f.got = ref, req
	if f.err != nil {
		return CredentialsResponse{}, f.err
	}
	return CredentialsResponse{CACert: "PEM", CAFile: "/ca.pem", BundleFile: "/bundle.pem"}, nil
}

func put(t *testing.T, s *Server, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, path, strings.NewReader(body)))
	return rec
}

func TestSetNetworkCredentials(t *testing.T) {
	f := &fakeCreds{}
	s := newTestServer(f)
	rec := put(t, s, "/v1.47/sax/networks/sbx/credentials", `{"Credentials":[{"Host":"api.test","Port":443,"Header":"Authorization","Value":"Bearer x"}]}`)
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var resp CredentialsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.BundleFile != "/bundle.pem" {
		t.Fatalf("%+v %v", resp, err)
	}
	if f.ref != "sbx" || len(f.got.Credentials) != 1 || f.got.Credentials[0].Value != "Bearer x" {
		t.Fatalf("backend got %q %+v", f.ref, f.got)
	}
	f.err = errs.Invalid("no")
	if rec := put(t, s, "/sax/networks/sbx/credentials", `{}`); rec.Code != 400 {
		t.Errorf("backend error: %d", rec.Code)
	}
	if rec := put(t, s, "/sax/networks/sbx/credentials", `{`); rec.Code != 400 {
		t.Errorf("bad body: %d", rec.Code)
	}
	// a value never comes back in an error
	f.err = nil
	if rec := put(t, s, "/sax/networks/sbx/credentials", `{"Credentials":[{"Value":"`+strings.Repeat("x", 2<<20)+`"}]}`); rec.Code != 400 || strings.Contains(rec.Body.String(), "xxxx") {
		t.Errorf("oversized body: %d", rec.Code)
	}
}

func TestSetNetworkCredentialsUnsupported(t *testing.T) {
	s := newTestServer(fakeBackend{})
	if rec := put(t, s, "/sax/networks/sbx/credentials", `{}`); rec.Code != http.StatusNotFound { // as from an engine without the route
		t.Errorf("%d", rec.Code)
	}
}
