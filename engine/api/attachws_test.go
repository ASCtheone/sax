package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

func TestAttachWebsocket(t *testing.T) {
	fc := &fakeContainers{}
	srv := httptest.NewServer(containersServer(fc))
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1.47/containers/web/attach/ws?stream=1&stdin=1&stdout=1&stderr=1"
	c, err := websocket.Dial(url, "", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte("hi\n")); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	var got strings.Builder
	buf := make([]byte, 64)
	for !strings.Contains(got.String(), "err\n") {
		n, err := c.Read(buf)
		if err != nil {
			t.Fatalf("read after %q: %v", got.String(), err)
		}
		got.Write(buf[:n])
	}
	if got.String() != "echo:hi\nerr\n" {
		t.Fatalf("got %q", got.String())
	}
	if _, err := c.Read(buf); err != io.EOF {
		t.Fatalf("socket not closed after the backend returned: %v", err)
	}
	if fc.calls[0] != "attach web stdin=true stream=true" {
		t.Fatalf("calls %v", fc.calls)
	}
}

func TestAttachWebsocketErrors(t *testing.T) {
	s := containersServer(&fakeContainers{})
	rec := doBody(t, s, http.MethodGet, "/containers/stopped/attach/ws?stream=1", "", map[string]string{"Upgrade": "websocket"})
	if rec.Code != 409 {
		t.Fatalf("stopped = %d %s", rec.Code, rec.Body)
	}
	rec = doBody(t, s, http.MethodGet, "/containers/web/attach/ws?stream=1", "", nil) // not a websocket request
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "not a websocket handshake") {
		t.Fatalf("plain GET = %d %s", rec.Code, rec.Body)
	}
}

func TestWSAttachNoHijackDoesNotCrash(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/containers/x/attach/ws", http.NoBody)
	for k, v := range map[string]string{"Upgrade": "websocket", "Connection": "Upgrade", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ==", "Sec-WebSocket-Version": "13", "Origin": "http://x"} {
		r.Header.Set(k, v)
	}
	a := newWSAttach(httptest.NewRecorder(), r) // a recorder cannot be hijacked
	if _, err := a.open(false); err != errHandshake {
		t.Fatalf("open = %v", err)
	}
	a.close()
}
