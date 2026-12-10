package api

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// echoBuildKit echoes /grpc connections and records session headers.
type echoBuildKit struct{ sessions chan string }

func (echoBuildKit) ServeGRPC(conn net.Conn) {
	defer conn.Close()
	_, _ = io.Copy(conn, conn)
}

func (e echoBuildKit) ServeSession(_ context.Context, conn net.Conn, h http.Header) error {
	e.sessions <- h.Get("X-Docker-Expose-Session-Uuid")
	_, _ = io.Copy(conn, conn)
	return nil
}

// upgrade sends one Upgrade request on a raw connection and returns it
// with the response status line.
func upgrade(t *testing.T, addr, path, proto string) (net.Conn, *bufio.Reader, string) {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	req := "POST " + path + " HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: " + proto + "\r\nX-Docker-Expose-Session-Uuid: u1\r\n\r\n"
	if _, err := c.Write([]byte(req)); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(c)
	line, _ := br.ReadString('\n')
	for { // skip the headers
		h, err := br.ReadString('\n')
		if err != nil || h == "\r\n" {
			break
		}
	}
	return c, br, strings.TrimSpace(line)
}

func TestBuildKitEndpoints(t *testing.T) {
	bk := echoBuildKit{sessions: make(chan string, 1)}
	s := New(Config{Version: "t", BuildKit: bk}, fakeBackend{}, fakeHost{})
	ts := httptest.NewServer(s)
	defer ts.Close()
	addr := strings.TrimPrefix(ts.URL, "http://")
	for _, path := range []string{"/grpc", "/v1.51/session"} {
		c, br, status := upgrade(t, addr, path, "h2c")
		if !strings.Contains(status, "101") {
			t.Fatalf("%s: %q", path, status)
		}
		if _, err := c.Write([]byte("ping")); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 4)
		if _, err := io.ReadFull(br, buf); err != nil || string(buf) != "ping" {
			t.Fatalf("%s echo = %q %v", path, buf, err)
		}
		c.Close()
	}
	if got := <-bk.sessions; got != "u1" {
		t.Fatalf("session header = %q", got)
	}
	_, _, status := upgrade(t, addr, "/grpc", "tcp")
	if !strings.Contains(status, "400") {
		t.Fatalf("wrong proto = %q", status)
	}
	if rec := do(t, s, http.MethodGet, "/_ping"); rec.Header().Get("Builder-Version") != "2" {
		t.Fatalf("ping = %v", rec.Header())
	}
	none := newTestServer(fakeBackend{})
	if rec := do(t, none, http.MethodPost, "/grpc"); rec.Code != http.StatusNotFound {
		t.Fatalf("no builder = %d", rec.Code)
	}
	if rec := do(t, none, http.MethodGet, "/_ping"); rec.Header().Get("Builder-Version") != "" {
		t.Fatalf("ping without builder = %v", rec.Header())
	}
}
