package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHealth(t *testing.T) {
	h := Handler(Build{Version: "v1.0.0"})
	for _, p := range []string{"/healthz", "/livez", "/readyz"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != 200 || rec.Body.String() != "ok" {
			t.Errorf("%s: %d %q", p, rec.Code, rec.Body.String())
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/healthz", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /healthz: %d", rec.Code)
	}
}

func TestVersion(t *testing.T) {
	rec := httptest.NewRecorder()
	Handler(Build{Version: "v1.23.0", Commit: "abc", Date: "2026-12-29"}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/version", nil))
	var v versionInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("%v %q", err, rec.Body.String())
	}
	if v.Major != "1" || v.Minor != "32" || v.GitVersion != "v1.32.0-sax.v1.23.0" || v.GitCommit != "abc" ||
		v.BuildDate != "2026-12-29" || !strings.HasPrefix(v.GoVersion, "go") || !strings.Contains(v.Platform, "/") {
		t.Fatalf("%+v", v)
	}
}

func TestServeAndShutdown(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, l, Build{Version: "v1"}) }()
	resp, err := http.Get("http://" + l.Addr().String() + "/version")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(b), `"gitVersion":"v1.32.0-sax.v1"`) {
		t.Fatalf("body %s", b)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no shutdown")
	}
}

func TestServeListenerError(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	if err := Serve(context.Background(), l, Build{}); err == nil || errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("closed listener: %v", err)
	}
}
