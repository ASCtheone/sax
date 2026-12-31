package apiserver

import (
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func onNode(node string) map[string]any {
	return map[string]any{"required": map[string]any{"nodeSelectorTerms": []any{map[string]any{"matchExpressions": []any{
		map[string]any{"key": "kubernetes.io/hostname", "operator": "In", "values": []string{node}}}}}}}
}

func TestVolumeArchive(t *testing.T) {
	_, h := testServer(t)
	agent := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_, _ = fmt.Fprintf(w, "%s %s %s %s", r.Method, r.URL.Path, r.URL.RawQuery, body)
	}))
	t.Cleanup(agent.Close)
	host, p, _ := net.SplitHostPort(agent.Listener.Addr().String())
	port, _ := strconv.Atoi(p)
	expect(t, do(t, h, http.MethodPost, nodesPath, agentNode("n1", []map[string]any{{"type": "InternalIP", "address": host}}, port)), 201, "")
	expect(t, do(t, h, http.MethodPost, nodesPath, agentNode("bare", nil, 0)), 201, "")
	for name, aff := range map[string]any{"v1": onNode("n1"), "v-bare": onNode("bare"), "v-gone": onNode("gone"), "v-any": nil} {
		spec := map[string]any{}
		if aff != nil {
			spec["nodeAffinity"] = aff
		}
		expect(t, do(t, h, http.MethodPost, "/api/v1/persistentvolumes", pv(name, spec)), 201, "")
	}
	call := func(method, path string, body string, org ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if org != nil {
			r.TLS = &tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{{Subject: pkix.Name{CommonName: "x", Organization: org}}}}}
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}
	if rec := call("GET", VolumesPath+"/v1/export", ""); rec.Code != 403 {
		t.Fatalf("no certificate: %d", rec.Code)
	}
	if rec := call("GET", VolumesPath+"/v1/export?compress=gzip", "", adminGroup); rec.Code != 200 || rec.Body.String() != "GET /volumes/v1/export compress=gzip " {
		t.Fatalf("export %d %q", rec.Code, rec.Body.String())
	}
	if rec := call("PUT", VolumesPath+"/v1/import?replace=1", "data", adminGroup); rec.Code != 200 || rec.Body.String() != "PUT /volumes/v1/import replace=1 data" {
		t.Fatalf("import %d %q", rec.Code, rec.Body.String())
	}
	for _, tc := range []struct {
		method, path string
		code         int
		reason       metav1.StatusReason
	}{
		{"PUT", VolumesPath + "/v1/export", 404, metav1.StatusReasonNotFound},
		{"GET", VolumesPath + "/v1/import", 404, metav1.StatusReasonNotFound},
		{"GET", VolumesPath + "/nope/export", 404, metav1.StatusReasonNotFound},
		{"GET", VolumesPath + "/v-any/export", 400, metav1.StatusReasonBadRequest},
		{"GET", VolumesPath + "/v-gone/export", 404, metav1.StatusReasonNotFound},
		{"GET", VolumesPath + "/v-bare/export", 503, metav1.StatusReasonServiceUnavailable},
	} {
		expect(t, call(tc.method, tc.path, "", adminGroup), tc.code, tc.reason)
	}
	// an agent that doesn't answer
	agent.Close()
	expect(t, call("GET", VolumesPath+"/v1/export", "", adminGroup), 503, metav1.StatusReasonServiceUnavailable)
}
