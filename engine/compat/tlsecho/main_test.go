package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEcho(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "https://echo.test/", nil)
	req.Header.Set("Authorization", "Bearer x")
	echo(rec, req)
	if want := "authorization=Bearer x\nx-api-key=\nhost=echo.test\n"; rec.Body.String() != want {
		t.Errorf("%q", rec.Body.String())
	}
}

func TestFetch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(echo))
	defer srv.Close()
	var b strings.Builder
	if err := fetch(&b, srv.URL, "Bearer fake"); err != nil || !strings.HasPrefix(b.String(), "authorization=Bearer fake\n") {
		t.Fatalf("%q %v", b.String(), err)
	}
	nf := httptest.NewServer(http.NotFoundHandler())
	defer nf.Close()
	if err := fetch(&b, nf.URL, ""); err == nil {
		t.Error("404 accepted")
	}
}
