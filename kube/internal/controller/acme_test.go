package controller

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/acme"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/asc/sax/kube/internal/ingress"
)

// fakeCA is just enough of an ACME server (RFC 8555) for x/crypto/acme:
// it checks HTTP-01 answers in the cluster's challenge secret, as nodes'
// ingresses would serve them, against its account key's thumbprint.
type fakeCA struct {
	t       *testing.T
	srv     *httptest.Server
	client  kubernetes.Interface
	caKey   *ecdsa.PrivateKey
	ca      *x509.Certificate
	reject  string // a host whose challenge it fails
	mu      sync.Mutex
	thumb   string
	n       int
	orders  map[string]*fakeOrder
	authzs  map[string]*fakeAuthz
	certs   map[string][]byte
	ordered []string
}

type fakeOrder struct {
	hosts  []string
	authzs []string
	status string
	cert   string
}

type fakeAuthz struct {
	host, token, status string
}

func newFakeCA(t *testing.T, client kubernetes.Interface) *fakeCA {
	f := &fakeCA{t: t, client: client, orders: map[string]*fakeOrder{}, authzs: map[string]*fakeAuthz{}, certs: map[string][]byte{}}
	var err error
	if f.caKey, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fake ACME CA"}, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &f.caKey.PublicKey, f.caKey)
	if err != nil {
		t.Fatal(err)
	}
	f.ca, _ = x509.ParseCertificate(der)
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeCA) url(p string) string { return f.srv.URL + p }

func (f *fakeCA) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Replay-Nonce", fmt.Sprintf("n%d", time.Now().UnixNano()))
	if r.URL.Path == "/dir" {
		writeJSON(w, 200, map[string]string{"newNonce": f.url("/nonce"), "newAccount": f.url("/account"), "newOrder": f.url("/order")})
		return
	}
	if r.URL.Path == "/nonce" {
		w.WriteHeader(http.StatusOK)
		return
	}
	var jws struct{ Protected, Payload string }
	if err := json.NewDecoder(r.Body).Decode(&jws); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	payload, _ := base64.RawURLEncoding.DecodeString(jws.Payload)
	f.mu.Lock()
	defer f.mu.Unlock()
	switch path := r.URL.Path; {
	case path == "/account":
		prot, _ := base64.RawURLEncoding.DecodeString(jws.Protected)
		var h struct{ JWK json.RawMessage }
		_ = json.Unmarshal(prot, &h)
		if len(h.JWK) > 0 {
			f.thumb = thumbprint(f.t, h.JWK)
		}
		w.Header().Set("Location", f.url("/acct/1"))
		writeJSON(w, 201, map[string]any{"status": "valid"})
	case path == "/order":
		var req struct{ Identifiers []acme.AuthzID }
		_ = json.Unmarshal(payload, &req)
		f.n++
		id := fmt.Sprint(f.n)
		o := &fakeOrder{status: "pending"}
		for i, ident := range req.Identifiers {
			aid := fmt.Sprintf("%s-%d", id, i)
			f.authzs[aid] = &fakeAuthz{host: ident.Value, token: "tok" + aid, status: "pending"}
			o.hosts = append(o.hosts, ident.Value)
			o.authzs = append(o.authzs, aid)
		}
		f.orders[id] = o
		f.ordered = append(f.ordered, strings.Join(o.hosts, ","))
		w.Header().Set("Location", f.url("/orders/"+id))
		writeJSON(w, 201, f.orderJSON(id))
	case strings.HasPrefix(path, "/orders/"):
		id := strings.TrimPrefix(path, "/orders/")
		f.refresh(id)
		writeJSON(w, 200, f.orderJSON(id))
	case strings.HasPrefix(path, "/authz/"):
		writeJSON(w, 200, f.authzJSON(strings.TrimPrefix(path, "/authz/")))
	case strings.HasPrefix(path, "/chall/"):
		aid := strings.TrimPrefix(path, "/chall/")
		a := f.authzs[aid]
		if string(payload) == "{}" && a.status == "pending" {
			a.status = "invalid"
			s, err := f.client.CoreV1().Secrets(ingress.ChallengeNamespace).Get(r.Context(), ingress.ChallengeSecret, metav1.GetOptions{})
			if err == nil && a.host != f.reject && string(s.Data[a.token]) == a.token+"."+f.thumb {
				a.status = "valid"
			}
		}
		writeJSON(w, 200, f.challJSON(aid))
	case strings.HasPrefix(path, "/finalize/"):
		id := strings.TrimPrefix(path, "/finalize/")
		var req struct{ CSR string }
		_ = json.Unmarshal(payload, &req)
		der, _ := base64.RawURLEncoding.DecodeString(req.CSR)
		csr, err := x509.ParseCertificateRequest(der)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		tmpl := &x509.Certificate{SerialNumber: big.NewInt(int64(100 + f.n)), Subject: pkix.Name{CommonName: csr.DNSNames[0]}, DNSNames: csr.DNSNames,
			NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(90 * 24 * time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
		leaf, err := x509.CreateCertificate(rand.Reader, tmpl, f.ca, csr.PublicKey, f.caKey)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		f.certs[id] = append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leaf}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.ca.Raw})...)
		f.orders[id].status, f.orders[id].cert = "valid", f.url("/cert/"+id)
		writeJSON(w, 200, f.orderJSON(id))
	case strings.HasPrefix(path, "/cert/"):
		w.Header().Set("Content-Type", "application/pem-certificate-chain")
		_, _ = w.Write(f.certs[strings.TrimPrefix(path, "/cert/")])
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeCA) refresh(id string) {
	o := f.orders[id]
	if o.status != "pending" {
		return
	}
	ready := true
	for _, aid := range o.authzs {
		switch f.authzs[aid].status {
		case "invalid":
			o.status = "invalid"
			return
		case "pending":
			ready = false
		}
	}
	if ready {
		o.status = "ready"
	}
}

func (f *fakeCA) orderJSON(id string) map[string]any {
	o := f.orders[id]
	var urls []string
	var ids []acme.AuthzID
	for i, aid := range o.authzs {
		urls = append(urls, f.url("/authz/"+aid))
		ids = append(ids, acme.AuthzID{Type: "dns", Value: o.hosts[i]})
	}
	m := map[string]any{"status": o.status, "identifiers": ids, "authorizations": urls, "finalize": f.url("/finalize/" + id)}
	if o.cert != "" {
		m["certificate"] = o.cert
	}
	return m
}

func (f *fakeCA) authzJSON(aid string) map[string]any {
	a := f.authzs[aid]
	return map[string]any{"status": a.status, "identifier": map[string]string{"type": "dns", "value": a.host}, "challenges": []any{f.challJSON(aid)}}
}

func (f *fakeCA) challJSON(aid string) map[string]any {
	a := f.authzs[aid]
	return map[string]any{"type": "http-01", "url": f.url("/chall/" + aid), "token": a.token, "status": a.status}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// thumbprint is RFC 7638's of an EC JWK.
func thumbprint(t *testing.T, jwk json.RawMessage) string {
	var k struct{ Crv, X, Y string }
	if err := json.Unmarshal(jwk, &k); err != nil {
		t.Fatal(err)
	}
	x, _ := base64.RawURLEncoding.DecodeString(k.X)
	y, _ := base64.RawURLEncoding.DecodeString(k.Y)
	tp, err := acme.JWKThumbprint(&ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)})
	if err != nil {
		t.Fatal(err)
	}
	return tp
}

func (c *cluster) acmeIngress(name string, hosts ...string) {
	c.t.Helper()
	ing := &networkingv1.Ingress{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", Annotations: map[string]string{ingress.ACMEAnnotation: "true"}},
		Spec: networkingv1.IngressSpec{DefaultBackend: &networkingv1.IngressBackend{Service: &networkingv1.IngressServiceBackend{Name: "web",
			Port: networkingv1.ServiceBackendPort{Number: 80}}}, TLS: []networkingv1.IngressTLS{{Hosts: hosts, SecretName: name + "-tls"}}}}
	if _, err := c.client.NetworkingV1().Ingresses("default").Create(c.ctx, ing, metav1.CreateOptions{}); err != nil {
		c.t.Fatal(err)
	}
}

func TestACME(t *testing.T) {
	c := newCluster(t)
	ca := newFakeCA(t, c.client)
	ca.reject = "bad.example.com"
	c.runWith("one", func(o *Options) {
		o.ACME = ACME{Directory: ca.url("/dir"), Email: "ops@example.com", Publish: 10 * time.Millisecond}
	})
	c.acmeIngress("app", "app.example.com", "www.example.com")
	var s *corev1.Secret
	c.eventually("app-tls has a certificate", func() (bool, string) {
		var err error
		s, err = c.client.CoreV1().Secrets("default").Get(c.ctx, "app-tls", metav1.GetOptions{})
		if err != nil {
			return false, err.Error()
		}
		return s.Type == corev1.SecretTypeTLS && len(s.Data[corev1.TLSPrivateKeyKey]) > 0, string(s.Type)
	})
	block, _ := pem.Decode(s.Data[corev1.TLSCertKey])
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca.ca)
	for _, h := range []string{"app.example.com", "www.example.com"} {
		if _, err := cert.Verify(x509.VerifyOptions{DNSName: h, Roots: pool}); err != nil {
			t.Errorf("%s: %v", h, err)
		}
	}
	// answers are taken down after; the account is kept
	c.eventually("challenges removed", func() (bool, string) {
		ch, err := c.client.CoreV1().Secrets(ingress.ChallengeNamespace).Get(c.ctx, ingress.ChallengeSecret, metav1.GetOptions{})
		return err == nil && len(ch.Data) == 0, fmt.Sprint(err)
	})
	if _, err := c.client.CoreV1().Secrets(ingress.ChallengeNamespace).Get(c.ctx, acmeAccountSecret, metav1.GetOptions{}); err != nil {
		t.Fatal(err)
	}
	// a failed challenge leaves no certificate; a wildcard isn't ordered
	c.acmeIngress("bad", "bad.example.com")
	c.acmeIngress("wild", "*.example.com")
	c.eventually("bad ordered", func() (bool, string) {
		ca.mu.Lock()
		defer ca.mu.Unlock()
		return strings.Contains(strings.Join(ca.ordered, " "), "bad.example.com"), fmt.Sprint(ca.ordered)
	})
	time.Sleep(200 * time.Millisecond)
	for _, name := range []string{"bad-tls", "wild-tls"} {
		if _, err := c.client.CoreV1().Secrets("default").Get(c.ctx, name, metav1.GetOptions{}); err == nil {
			t.Errorf("%s exists", name)
		}
	}
	ca.mu.Lock()
	orders := len(ca.ordered)
	ca.mu.Unlock()
	if strings.Contains(fmt.Sprint(ca.ordered), "*") || orders < 2 {
		t.Errorf("orders %v", ca.ordered)
	}
}

func TestACMECurrent(t *testing.T) {
	c := newCluster(t)
	now := time.Now()
	a := &acmeCerts{client: c.client, now: func() time.Time { return now }}
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	mk := func(name string, days int, hosts ...string) {
		tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: hosts, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Duration(days) * 24 * time.Hour)}
		der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
		s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"}, Type: corev1.SecretTypeTLS,
			Data: map[string][]byte{corev1.TLSCertKey: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), corev1.TLSPrivateKeyKey: []byte("k")}}
		if _, err := c.client.CoreV1().Secrets("default").Create(c.ctx, s, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	mk("fresh", 60, "a.example.com")
	mk("due", 20, "a.example.com")
	for name, want := range map[string]bool{"fresh": true, "due": false, "missing": false} {
		if got := a.current(c.ctx, "default", name, []string{"a.example.com"}); got != want {
			t.Errorf("%s: %v", name, got)
		}
	}
	if a.current(c.ctx, "default", "fresh", []string{"b.example.com"}) {
		t.Error("a certificate for other hosts is current")
	}
	// storing into a secret of another type is refused
	if _, err := c.client.CoreV1().Secrets("default").Create(c.ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "opaque", Namespace: "default"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := a.store(c.ctx, "default", "opaque", map[string][]byte{}); err == nil {
		t.Error("stored into an Opaque secret")
	}
	if err := a.store(c.ctx, "default", "due", map[string][]byte{corev1.TLSCertKey: []byte("new")}); err != nil {
		t.Fatal(err)
	}
}
