package apiserver

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	admissionv1 "k8s.io/api/admission/v1"
)

// testCert is a CA (as PEM) and a certificate it signed for names and
// 127.0.0.1, made for the test: nothing secret is kept.
func testCert(t *testing.T, names ...string) ([]byte, tls.Certificate) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	caTmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "webhook test CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(caDER)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "webhook"}, DNSNames: names,
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	return caPEM, tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// fakeWebhook is an HTTPS admission webhook: answer decides each
// review's response (its uid is filled in); it keeps what it got.
type fakeWebhook struct {
	srv    *httptest.Server
	ca     []byte
	mu     sync.Mutex
	got    []*admissionv1.AdmissionRequest
	answer func(*admissionv1.AdmissionRequest) *admissionv1.AdmissionResponse
}

func newFakeWebhook(t *testing.T, answer func(*admissionv1.AdmissionRequest) *admissionv1.AdmissionResponse, names ...string) *fakeWebhook {
	t.Helper()
	f := &fakeWebhook{answer: answer}
	ca, cert := testCert(t, names...)
	f.ca = ca
	f.srv = httptest.NewUnstartedServer(http.HandlerFunc(f.serve))
	f.srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	f.srv.StartTLS()
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeWebhook) serve(w http.ResponseWriter, r *http.Request) {
	var review admissionv1.AdmissionReview
	if err := json.NewDecoder(r.Body).Decode(&review); err != nil || review.Request == nil {
		http.Error(w, "bad review", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.got = append(f.got, review.Request)
	f.mu.Unlock()
	resp := f.answer(review.Request)
	resp.UID = review.Request.UID
	review.Response, review.Request = resp, nil
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(review)
}

func (f *fakeWebhook) requests() []*admissionv1.AdmissionRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*admissionv1.AdmissionRequest(nil), f.got...)
}

func (f *fakeWebhook) url(path string) string { return f.srv.URL + path }

func (f *fakeWebhook) port() int { return f.srv.Listener.Addr().(*net.TCPAddr).Port }

// webhookTestServer is a test server calling webhooks.
func webhookTestServer(t *testing.T) (*Server, http.Handler, *webhookAdmission) {
	t.Helper()
	s, h := testServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := s.EnableAdmissionWebhooks(ctx, t.Logf); err != nil {
		t.Fatal(err)
	}
	return s, h, s.admitters[len(s.admitters)-1].(*webhookAdmission)
}

// waitHooks waits until the cache has m mutating and v validating
// webhooks.
func waitHooks(t *testing.T, a *webhookAdmission, m, v int) {
	t.Helper()
	eventually(t, func() bool {
		mut, val := a.cache.hooks()
		return len(mut) == m && len(val) == v
	})
}

// allow allows every request.
func allow(*admissionv1.AdmissionRequest) *admissionv1.AdmissionResponse {
	return &admissionv1.AdmissionResponse{Allowed: true}
}

// webhookConfig is a configuration of kind (Mutating or Validating)
// named name with webhook hook, which may be edited.
func webhookConfig(kind, name string, hook map[string]any) map[string]any {
	return map[string]any{"apiVersion": "admissionregistration.k8s.io/v1", "kind": kind + "WebhookConfiguration",
		"metadata": map[string]any{"name": name}, "webhooks": []any{hook}}
}

// configMapHook is a webhook for ConfigMap creates and updates at url,
// trusting ca.
func configMapHook(name, url string, ca []byte) map[string]any {
	return map[string]any{"name": name, "sideEffects": "None", "admissionReviewVersions": []any{"v1"},
		"clientConfig": map[string]any{"url": url, "caBundle": ca},
		"rules": []any{map[string]any{"operations": []any{"CREATE", "UPDATE"}, "apiGroups": []any{""},
			"apiVersions": []any{"v1"}, "resources": []any{"configmaps"}}}}
}

const (
	mutatingPath   = "/apis/admissionregistration.k8s.io/v1/mutatingwebhookconfigurations"
	validatingPath = "/apis/admissionregistration.k8s.io/v1/validatingwebhookconfigurations"
)

func configMap(name string, labels map[string]any) map[string]any {
	return map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": name, "labels": labels}, "data": map[string]any{"a": "1"}}
}
