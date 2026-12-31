package apiserver

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/http"
	"strings"
	"testing"
	"time"

	certificatesv1 "k8s.io/api/certificates/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const certificatesGV = "/apis/certificates.k8s.io/v1"

// testCSR is a PEM certificate request and its DER form.
func testCSR(t *testing.T) (pemCSR, der []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err = x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "app.example.com"}}, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}), der
}

// testCertPEM is a self-signed certificate, PEM encoded.
func testCertPEM(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "root.example.com"},
		NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func TestCertificateSigningRequests(t *testing.T) {
	_, h := testServer(t)
	req, _ := testCSR(t)
	path := certificatesGV + "/certificatesigningrequests"
	spec := func(request []byte, signer string, usages []any, extra map[string]any) map[string]any {
		sp := map[string]any{"request": request, "signerName": signer, "usages": usages}
		for k, v := range extra {
			sp[k] = v
		}
		return map[string]any{"spec": sp}
	}
	usages := []any{"digital signature", "client auth"}
	runKind(t, h, kindCase{
		path: path, obj: spec(req, "example.com/signer", usages, map[string]any{"expirationSeconds": 3600}),
		cells: []string{"example.com/signer", "", "60m", "Pending"},
		invalid: map[string]map[string]any{
			"not a request": spec([]byte("nope"), "example.com/signer", usages, nil),
			"no signer":     spec(req, "", usages, nil),
			"bad signer":    spec(req, "nodomain", usages, nil),
			"no usages":     spec(req, "example.com/signer", []any{}, nil),
			"bad usage":     spec(req, "example.com/signer", []any{"flying"}, nil),
			"short":         spec(req, "example.com/signer", usages, map[string]any{"expirationSeconds": 60}),
		},
		update:        `{"metadata":{"labels":{"a":"b"}}}`,
		fieldSelector: "spec.signerName%3Dexample.com/signer",
		status:        `{"status":{"conditions":[{"type":"Custom","status":"True","lastUpdateTime":"2026-12-29T12:00:00Z","lastTransitionTime":"2026-12-29T12:00:00Z"}]}}`,
		statusAt:      []string{"status", "conditions"},
		want: []any{map[string]any{"type": "Custom", "status": "True", "lastUpdateTime": "2026-12-29T12:00:00Z",
			"lastTransitionTime": "2026-12-29T12:00:00Z"}},
	})
}

func TestCSRApproval(t *testing.T) {
	_, h := testServer(t)
	req, _ := testCSR(t)
	path := certificatesGV + "/certificatesigningrequests"
	expect(t, do(t, h, http.MethodPost, path, map[string]any{"metadata": map[string]any{"name": "c"},
		"spec": map[string]any{"request": req, "signerName": "example.com/s", "usages": []any{"client auth"}}}), 201, "")
	cond := func(typ string) string {
		return `{"status":{"conditions":[{"type":"` + typ + `","status":"True","reason":"ByTest"}]}}`
	}
	cert := testCertPEM(t)
	certPatch := `{"status":{"certificate":"` + b64(cert) + `"}}`
	// a certificate before approval is refused; /status can't approve
	expect(t, do(t, h, http.MethodPatch, path+"/c/status", certPatch, "Content-Type", mergePatch), 422, metav1.StatusReasonInvalid)
	m := expect(t, do(t, h, http.MethodPatch, path+"/c/status", cond("Approved"), "Content-Type", mergePatch), 200, "")
	if dig(m, "status", "conditions") != nil {
		t.Fatalf("/status approved %v", m["status"])
	}
	// /approval approves, and changes nothing else
	m = expect(t, do(t, h, http.MethodPatch, path+"/c/approval", `{"spec":{"signerName":"example.com/other"},"status":{"conditions":[{"type":"Approved","status":"True","reason":"ByTest"}]}}`, "Content-Type", mergePatch), 200, "")
	if dig(m, "spec", "signerName") != "example.com/s" || dig(m, "status", "conditions").([]any)[0].(map[string]any)["lastUpdateTime"] == nil {
		t.Fatalf("approved %v", m)
	}
	expect(t, do(t, h, http.MethodPatch, path+"/c/approval", `{"status":{"conditions":[{"type":"Approved","status":"True"},{"type":"Denied","status":"True"}]}}`, "Content-Type", mergePatch), 422, metav1.StatusReasonInvalid)
	expect(t, do(t, h, http.MethodPatch, path+"/c/approval", `{"status":{"conditions":[]}}`, "Content-Type", mergePatch), 422, metav1.StatusReasonInvalid)
	expect(t, do(t, h, http.MethodPatch, path+"/c/status", `{"status":{"certificate":"`+b64("junk")+`"}}`, "Content-Type", mergePatch), 422, metav1.StatusReasonInvalid)
	expect(t, do(t, h, http.MethodPatch, path+"/c/status", certPatch, "Content-Type", mergePatch), 200, "")
	other := testCertPEM(t)
	expect(t, do(t, h, http.MethodPatch, path+"/c/status", `{"status":{"certificate":"`+b64(other)+`"}}`, "Content-Type", mergePatch), 422, metav1.StatusReasonInvalid)
	tbl := expect(t, do(t, h, http.MethodGet, path+"/c", nil, "Accept", tableAccept), 200, "")
	if cells := tbl["rows"].([]any)[0].(map[string]any)["cells"].([]any); cells[4] != "Approved,Issued" {
		t.Fatalf("cells %v", cells)
	}
	if d := discovered(t, h, certificatesGV, "certificatesigningrequests/approval"); d["kind"] != "CertificateSigningRequest" {
		t.Fatalf("discovery %v", d)
	}
}

func TestCSRRequestor(t *testing.T) {
	s, _ := testServer(t)
	res := s.byGV[certificatesv1.SchemeGroupVersion]["certificatesigningrequests"]
	obj := res.newObj()
	res.creator(User{Name: "alice", UID: "u1", Groups: []string{"g"}, Extra: map[string][]string{"k": {"v"}}}, obj)
	if m, _ := asMap(obj); dig(m, "spec", "username") != "alice" || dig(m, "spec", "extra", "k") == nil {
		t.Fatalf("requestor %v", m)
	}
}

func TestClusterTrustBundles(t *testing.T) {
	_, h := testServer(t)
	cert := testCertPEM(t)
	path := certificatesGV + "/clustertrustbundles"
	runKind(t, h, kindCase{
		path: path, obj: map[string]any{"spec": map[string]any{"trustBundle": cert}},
		cells: []string{"<none>"},
		invalid: map[string]map[string]any{
			"empty":   {"spec": map[string]any{"trustBundle": ""}},
			"garbage": {"spec": map[string]any{"trustBundle": "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"}},
		},
		update:  `{"spec":{"trustBundle":` + jsonString(cert+cert) + `}}`,
		refused: `{"spec":{"signerName":"example.com/x"}}`,
	})
	expect(t, do(t, h, http.MethodPost, path, map[string]any{"metadata": map[string]any{"name": "example.com:signer:a"},
		"spec": map[string]any{"signerName": "example.com/signer", "trustBundle": cert}}), 201, "")
	expect(t, do(t, h, http.MethodPost, path, map[string]any{"metadata": map[string]any{"name": "wrong"},
		"spec": map[string]any{"signerName": "example.com/signer", "trustBundle": cert}}), 422, metav1.StatusReasonInvalid)
	if got := names(expect(t, do(t, h, http.MethodGet, path+"?fieldSelector=spec.signerName%3Dexample.com/signer", nil), 200, "")); len(got) != 1 {
		t.Fatalf("by signer %v", got)
	}
}

func TestPodCertificateRequests(t *testing.T) {
	_, h := testServer(t)
	_, der := testCSR(t)
	pcr := func(drop string, extra map[string]any) map[string]any {
		sp := map[string]any{"signerName": "example.com/pods", "podName": "p", "podUID": "u1", "serviceAccountName": "default",
			"serviceAccountUID": "u2", "nodeName": "node-1", "nodeUID": "u3", "stubPKCS10Request": der}
		delete(sp, drop)
		for k, v := range extra {
			sp[k] = v
		}
		return map[string]any{"spec": sp}
	}
	runKind(t, h, kindCase{
		path: certificatesGV + "/namespaces/default/podcertificaterequests", namespaced: true, obj: pcr("", nil),
		cells:         []string{"example.com/pods", "p", "default", "node-1"},
		fieldSelector: "spec.podName%3Dp",
		invalid: map[string]map[string]any{
			"no pod":  pcr("podName", nil),
			"no stub": pcr("stubPKCS10Request", nil),
			"expiry":  pcr("", map[string]any{"maxExpirationSeconds": 60}),
		},
		update:   `{"metadata":{"labels":{"a":"b"}}}`,
		refused:  `{"spec":{"podName":"q"}}`,
		status:   `{"status":{"conditions":[{"type":"Denied","status":"True","reason":"No","message":"no","lastTransitionTime":"2026-12-29T12:00:00Z"}]}}`,
		statusAt: []string{"status", "conditions"},
		want:     []any{map[string]any{"type": "Denied", "status": "True", "reason": "No", "message": "no", "lastTransitionTime": "2026-12-29T12:00:00Z"}},
	})
}

func b64(s string) string { return strings.TrimSuffix(string(mustJSON([]byte(s))[1:]), `"`) }

func jsonString(s string) string { return string(mustJSON(s)) }
