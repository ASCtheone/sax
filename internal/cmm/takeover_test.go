package cmm

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// engineOnSocket serves h on a unix socket and returns its unix:// host.
func engineOnSocket(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "eng")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return "unix://" + sock
}

func TestEnginePorts(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   string // "" = no error
	}{
		{"ok", 200, `{"ports":[]}`, ""},
		{"conflict", 409, `{"message":"web-1 publishes no ports"}`, "publishes no ports (409)"},
		{"old engine", 404, `{"message":"POST /sax/containers/x/ports/takeover: not implemented by sax yet"}`, "update sax"},
		{"plain text", 500, "boom", "boom (500)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			host := engineOnSocket(t, func(w http.ResponseWriter, r *http.Request) {
				got = r.Method + " " + r.URL.Path + "?" + r.URL.RawQuery
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			e, err := NewEnginePorts(host)
			if err != nil {
				t.Fatal(err)
			}
			err = e.TakeoverPorts(context.Background(), "new", "old one")
			if got != "POST /sax/containers/new/ports/takeover?from=old+one" {
				t.Fatalf("request %q", got)
			}
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
		})
	}
}

func TestNewEnginePortsHosts(t *testing.T) {
	if e, err := NewEnginePorts("tcp://127.0.0.1:2375"); err != nil || e.base != "http://127.0.0.1:2375" {
		t.Fatalf("tcp: %+v %v", e, err)
	}
	if _, err := NewEnginePorts("npipe:////./pipe/x"); err == nil {
		t.Fatal("npipe accepted")
	}
	if _, err := NewEnginePorts("://bad"); err == nil {
		t.Fatal("bad url accepted")
	}
	e, _ := NewEnginePorts("tcp://127.0.0.1:1")
	if err := e.TakeoverPorts(context.Background(), "a", "b"); err == nil {
		t.Fatal("no engine, no error")
	}
}
