package apiserver

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
)

// A pod's log over a WebSocket, as kube-apiserver serves it: binary frames
// (binary.k8s.io) of the log.
func TestPodLogWebSocket(t *testing.T) {
	_, h := testServer(t)
	host, port := fakeAgent(t)
	expect(t, do(t, h, http.MethodPost, nodesPath, agentNode("n1", []map[string]any{{"type": "InternalIP", "address": host}}, port)), 201, "")
	expect(t, do(t, h, http.MethodPost, podsPath, pod("p", map[string]any{"name": "c", "image": "i"})), 201, "")
	expect(t, do(t, h, http.MethodPost, podsPath+"/p/binding", `{"target":{"name":"n1"}}`), 201, "")
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	d := websocket.Dialer{Subprotocols: []string{"binary.k8s.io"}}
	conn, resp, err := d.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+podsPath+"/p/log?container=c", nil)
	if err != nil {
		t.Fatalf("dial: %v (%v)", err, resp)
	}
	defer conn.Close()
	if conn.Subprotocol() != "binary.k8s.io" {
		t.Errorf("protocol %q", conn.Subprotocol())
	}
	var got strings.Builder
	for {
		_, msg, err := conn.ReadMessage()
		if err != nil {
			break
		}
		got.Write(msg)
	}
	if got.String() != "/containerLogs/default/p/c " {
		t.Errorf("log %q", got.String())
	}
}
