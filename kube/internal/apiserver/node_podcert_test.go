package apiserver

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"net/http"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func stubCSR(t *testing.T) []byte {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

func podCertRequest(t *testing.T, node string) map[string]any {
	return map[string]any{"metadata": map[string]any{"generateName": "req-"}, "spec": map[string]any{
		"signerName": "e2e.example.com/s", "podName": "web", "podUID": "pu", "serviceAccountName": "robot", "serviceAccountUID": "su",
		"nodeName": node, "nodeUID": "nu", "stubPKCS10Request": stubCSR(t)}}
}

// TestNodePodCertificates: what a node's agent does for its pods'
// podCertificate and clusterTrustBundle sources.
func TestNodePodCertificates(t *testing.T) {
	_, admin, as, _ := tokenServer(t)
	n1, n2 := asNode(as, "n1"), asNode(as, "n2")
	boundPod(t, admin, "web", "n1", "robot")
	sa := "/api/v1/namespaces/default/serviceaccounts/robot"
	eventuallyRBAC(t, "its pod's account", func() bool { return do(t, n1, http.MethodGet, sa, nil).Code == 200 })
	expect(t, do(t, n2, http.MethodGet, sa, nil), 403, metav1.StatusReasonForbidden)

	pcrs := "/apis/certificates.k8s.io/v1/namespaces/default/podcertificaterequests"
	m := expect(t, do(t, n1, http.MethodPost, pcrs, podCertRequest(t, "n1")), 201, "")
	name, _ := dig(m, "metadata", "name").(string)
	expect(t, do(t, n1, http.MethodGet, pcrs+"/"+name, nil), 200, "")
	expect(t, do(t, n1, http.MethodPost, pcrs, podCertRequest(t, "n2")), 403, metav1.StatusReasonForbidden)
	expect(t, do(t, n1, http.MethodGet, "/apis/certificates.k8s.io/v1/clustertrustbundles", nil), 200, "")
}
