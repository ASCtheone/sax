package apiserver

import (
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// fakeAgent answers logs with what it was asked.
func fakeAgent(t *testing.T) (host string, port int) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("previous") == "true" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","message":"no previous","reason":"BadRequest","code":400}`)
			return
		}
		_, _ = fmt.Fprintf(w, "%s %s", r.URL.Path, r.URL.RawQuery)
	}))
	t.Cleanup(srv.Close)
	h, p, _ := net.SplitHostPort(srv.Listener.Addr().String())
	port, _ = strconv.Atoi(p)
	return h, port
}

func agentNode(name string, addrs []map[string]any, port int) map[string]any {
	return map[string]any{"metadata": map[string]any{"name": name},
		"status": map[string]any{"addresses": addrs, "daemonEndpoints": map[string]any{"kubeletEndpoint": map[string]any{"Port": port}}}}
}

func TestPodLog(t *testing.T) {
	_, h := testServer(t)
	host, port := fakeAgent(t)
	expect(t, do(t, h, http.MethodPost, nodesPath, agentNode("n1", []map[string]any{{"type": "Hostname", "address": "n1"}, {"type": "InternalIP", "address": host}}, port)), 201, "")
	expect(t, do(t, h, http.MethodPost, nodesPath, agentNode("bare", nil, 0)), 201, "")
	expect(t, do(t, h, http.MethodPost, podsPath, pod("p", map[string]any{"name": "c", "image": "i"})), 201, "")
	expect(t, do(t, h, http.MethodPost, podsPath+"/p/binding", `{"target":{"name":"n1"}}`), 201, "")
	rec := do(t, h, http.MethodGet, podsPath+"/p/log?follow=true&tailLines=3&pretty=true", nil)
	if rec.Code != 200 || rec.Body.String() != "/containerLogs/default/p/c follow=true&tailLines=3" {
		t.Fatalf("log %d %q", rec.Code, rec.Body.String())
	}
	expect(t, do(t, h, http.MethodGet, podsPath+"/p/log?previous=true", nil), 400, metav1.StatusReasonBadRequest)
	expect(t, do(t, h, http.MethodGet, podsPath+"/p/log?container=x", nil), 400, metav1.StatusReasonBadRequest)
	expect(t, do(t, h, http.MethodPost, podsPath+"/p/log", nil), 405, metav1.StatusReasonMethodNotAllowed)
	expect(t, do(t, h, http.MethodGet, podsPath+"/nope/log", nil), 404, metav1.StatusReasonNotFound)
	// a node without an address, one that's gone, one that doesn't answer
	expect(t, do(t, h, http.MethodPost, podsPath, pod("q", map[string]any{"name": "c", "image": "i"})), 201, "")
	expect(t, do(t, h, http.MethodPost, podsPath+"/q/binding", `{"target":{"name":"bare"}}`), 201, "")
	expect(t, do(t, h, http.MethodGet, podsPath+"/q/log", nil), 503, metav1.StatusReasonServiceUnavailable)
	expect(t, do(t, h, http.MethodPost, podsPath, pod("r", map[string]any{"name": "c", "image": "i"})), 201, "")
	expect(t, do(t, h, http.MethodPost, podsPath+"/r/binding", `{"target":{"name":"gone"}}`), 201, "")
	expect(t, do(t, h, http.MethodGet, podsPath+"/r/log", nil), 404, metav1.StatusReasonNotFound)
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	closed := l.Addr().(*net.TCPAddr).Port
	l.Close()
	expect(t, do(t, h, http.MethodPost, nodesPath, agentNode("dead", []map[string]any{{"type": "InternalIP", "address": "127.0.0.1"}}, closed)), 201, "")
	expect(t, do(t, h, http.MethodPost, podsPath, pod("s", map[string]any{"name": "c", "image": "i"})), 201, "")
	expect(t, do(t, h, http.MethodPost, podsPath+"/s/binding", `{"target":{"name":"dead"}}`), 201, "")
	expect(t, do(t, h, http.MethodGet, podsPath+"/s/log", nil), 503, metav1.StatusReasonServiceUnavailable)
	// exec needs a command, a stream, and an upgrade
	expect(t, do(t, h, http.MethodPost, podsPath+"/p/exec?stdout=true", nil), 400, metav1.StatusReasonBadRequest)
	expect(t, do(t, h, http.MethodPost, podsPath+"/p/exec?command=ls", nil), 400, metav1.StatusReasonBadRequest)
	expect(t, do(t, h, http.MethodPost, podsPath+"/p/exec?command=ls&stdout=true", nil), 400, metav1.StatusReasonBadRequest)
	expect(t, do(t, h, http.MethodPost, podsPath+"/p/exec?command=ls&stdout=true&container=x", nil), 400, metav1.StatusReasonBadRequest)
	expect(t, do(t, h, http.MethodDelete, podsPath+"/p/exec", nil), 405, metav1.StatusReasonMethodNotAllowed)
}

func TestPodContainer(t *testing.T) {
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p"}, Spec: corev1.PodSpec{
		Containers: []corev1.Container{{Name: "a"}, {Name: "b"}}, InitContainers: []corev1.Container{{Name: "i"}}}}
	if _, err := podContainer(p, ""); err == nil {
		t.Error("two containers, none named")
	}
	if c, err := podContainer(p, "i"); c != "i" || err != nil {
		t.Errorf("init %q %v", c, err)
	}
	p.Annotations = map[string]string{defaultContainerAnnotation: "b"}
	if c, err := podContainer(p, ""); c != "b" || err != nil {
		t.Errorf("default %q %v", c, err)
	}
	if got := nodeAddress(&corev1.Node{Status: corev1.NodeStatus{Addresses: []corev1.NodeAddress{
		{Type: corev1.NodeHostName, Address: "h"}, {Type: corev1.NodeExternalIP, Address: "198.51.100.1"}}}}); got != "198.51.100.1" {
		t.Errorf("address %q", got)
	}
	q, err := execQuery(url.Values{"command": {"sh", "-c", "x"}, "stdin": {"true"}, "tty": {"true"}, "container": {"c"}})
	if err != nil || q.Encode() != "command=sh&command=-c&command=x&input=1&tty=1" {
		t.Errorf("query %v %v", q.Encode(), err)
	}
}

func TestNodeTransportBehindNAT(t *testing.T) {
	s, _ := testServer(t)
	s.SetNodeTLS(&tls.Config{MinVersion: tls.VersionTLS12})
	if c := s.nodeTransport().TLSClientConfig; c.ServerName != "" || c.NextProtos[0] != "http/1.1" {
		t.Fatalf("plain %+v", c)
	}
	n := &corev1.Node{}
	n.Name = "mac"
	if c := s.nodeTransportFor(n).TLSClientConfig; c.ServerName != "" {
		t.Fatalf("not behind NAT: %q", c.ServerName)
	}
	n.Annotations = map[string]string{behindNATAnnotation: "true"}
	if c := s.nodeTransportFor(n).TLSClientConfig; c.ServerName != "mac" {
		t.Fatalf("behind NAT: %q", c.ServerName)
	}
	if s.nodeTLS.ServerName != "" {
		t.Fatal("changed the shared config")
	}
}
