package apiserver

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/asc/sax/kube/internal/store"
)

// testServer is a server on a fresh store, its clock at a fixed time.
func testServer(t *testing.T) (*Server, http.Handler) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "k.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s := New(st, Build{Version: "v1.25.0", Commit: "abc", Date: "2026-12-29"})
	s.now = func() time.Time { return time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC) }
	if err := s.Init(); err != nil {
		t.Fatal(err)
	}
	if err := s.Init(); err != nil { // again: nothing to do
		t.Fatal(err)
	}
	return s, s.Handler()
}

// do sends a request; body is JSON-encoded unless it is a string. hdr
// is header name, value pairs.
func do(t *testing.T, h http.Handler, method, path string, body any, hdr ...string) *httptest.ResponseRecorder {
	t.Helper()
	var r io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		r = strings.NewReader(b)
	case []byte:
		r = bytes.NewReader(b)
	default:
		r = bytes.NewReader(mustJSON(b))
	}
	req := httptest.NewRequest(method, path, r)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// decode decodes a response body into a map.
func decode(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return m
}

// expect checks a response's code and, for an error, its Status reason.
func expect(t *testing.T, rec *httptest.ResponseRecorder, code int, reason metav1.StatusReason) map[string]any {
	t.Helper()
	m := decode(t, rec)
	if rec.Code != code || (reason != "" && m["reason"] != string(reason)) {
		t.Fatalf("got %d %s, want %d %s", rec.Code, rec.Body.String(), code, reason)
	}
	return m
}

func dig(m map[string]any, path ...string) any {
	var v any = m
	for _, p := range path {
		mm, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = mm[p]
	}
	return v
}

func TestHealthAndVersion(t *testing.T) {
	s, h := testServer(t)
	for _, p := range []string{"/healthz", "/livez", "/readyz"} {
		if rec := do(t, h, http.MethodGet, p, nil); rec.Code != 200 || rec.Body.String() != "ok" {
			t.Errorf("%s: %d %q", p, rec.Code, rec.Body.String())
		}
	}
	s.SetReadyCheck(func() error { return errors.New("no quorum") })
	if rec := do(t, h, http.MethodGet, "/readyz", nil); rec.Code != 503 || !strings.Contains(rec.Body.String(), "no quorum") {
		t.Errorf("readyz without quorum: %d %q", rec.Code, rec.Body.String())
	}
	if rec := do(t, h, http.MethodGet, "/livez", nil); rec.Code != 200 {
		t.Errorf("livez without quorum: %d", rec.Code)
	}
	v := expect(t, do(t, h, http.MethodGet, "/version", nil), 200, "")
	if v["gitVersion"] != "v1.37.0-sax.v1.25.0" || v["major"] != "1" || v["minor"] != "37" || v["gitCommit"] != "abc" {
		t.Fatalf("%v", v)
	}
	expect(t, do(t, h, http.MethodGet, "/nope", nil), 404, metav1.StatusReasonNotFound)
}

func TestAuthenticated(t *testing.T) {
	s, _ := testServer(t)
	h := s.Authenticated(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	if rec := do(t, h, http.MethodGet, "/readyz", nil); rec.Code != 204 {
		t.Errorf("readyz without a certificate: %d", rec.Code)
	}
	expect(t, do(t, h, http.MethodGet, "/api/v1/namespaces", nil), 401, metav1.StatusReasonUnauthorized)
	req := httptest.NewRequest(http.MethodGet, "/api", nil)
	req.TLS = &tls.ConnectionState{}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Errorf("TLS without a verified certificate: %d", rec.Code)
	}
}

func TestServe(t *testing.T) {
	_, h := testServer(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, l, &http.Server{Handler: h}) }()
	resp, err := http.Get("http://" + l.Addr().String() + "/version")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	// a watch is open when the server stops: it is cut off
	wresp, err := http.Get("http://" + l.Addr().String() + "/api/v1/namespaces?watch=1")
	if err != nil {
		t.Fatal(err)
	}
	defer wresp.Body.Close()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no shutdown")
	}
	closed, _ := net.Listen("tcp", "127.0.0.1:0")
	closed.Close()
	if err := Serve(context.Background(), closed, &http.Server{}); err == nil {
		t.Fatal("served on a closed listener")
	}
}

func TestCompactLoop(t *testing.T) {
	s, h := testServer(t)
	expect(t, do(t, h, http.MethodPost, "/api/v1/namespaces", map[string]any{"metadata": map[string]any{"name": "a"}}), 201, "")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var leads atomic.Bool // a follower leaves it to the leader
	s.SetLeader(leads.Load)
	go func() { s.Compact(ctx, 10*time.Millisecond, t.Logf); close(done) }()
	time.Sleep(100 * time.Millisecond)
	if c, _ := s.st.CompactRevision(); c != 0 {
		t.Fatalf("a follower compacted to %d", c)
	}
	leads.Store(true)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if c, _ := s.st.CompactRevision(); c == 7 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the store was not compacted")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
}
