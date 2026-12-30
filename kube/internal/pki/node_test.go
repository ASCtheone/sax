package pki

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"net"
	"testing"
)

func TestSignNode(t *testing.T) {
	p := New(t.TempDir())
	if _, err := p.CAPEM(); err == nil {
		t.Fatal("a CA before Ensure")
	}
	if _, err := p.SignNode("n1", &x509.CertificateRequest{}); err == nil {
		t.Fatal("signed without a CA")
	}
	if err := p.Ensure(nil); err != nil {
		t.Fatal(err)
	}
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "system:masters"},
		IPAddresses: []net.IP{net.ParseIP("192.0.2.7")}, DNSNames: []string{"evil.example.com"}}, key)
	csr, _ := x509.ParseCertificateRequest(der)
	b, err := p.SignNode("n1", csr)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(b)
	c, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if c.Subject.CommonName != "system:node:n1" || c.Subject.Organization[0] != NodesGroup || len(c.DNSNames) != 1 || c.DNSNames[0] != "n1" {
		t.Fatalf("subject %v names %v", c.Subject, c.DNSNames)
	}
	caPEM, _ := p.CAPEM()
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caPEM)
	for _, usage := range []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth} {
		if _, err := c.Verify(x509.VerifyOptions{Roots: pool, DNSName: "192.0.2.7", KeyUsages: []x509.ExtKeyUsage{usage}}); err != nil {
			t.Errorf("usage %v: %v", usage, err)
		}
	}
	if c.VerifyHostname("evil.example.com") == nil {
		t.Error("took the CSR's other names")
	}
}
