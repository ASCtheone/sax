package pki

import (
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"time"
)

// Node certificates' subject, as Kubernetes' kubelets'.
const (
	NodeUserPrefix = "system:node:"
	NodesGroup     = "system:nodes"
)

// CAPEM is the CA's certificate.
func (p *PKI) CAPEM() ([]byte, error) {
	b, err := os.ReadFile(p.path(CACert))
	if err != nil {
		return nil, fmt.Errorf("pki: %w", err)
	}
	return b, nil
}

// SignNode is a year's certificate for node name, for its agent as a
// client of the API server and as the server of logs and exec: the
// CSR's key and IP addresses, and the node's name; nothing else the CSR
// asks for.
func (p *PKI) SignNode(name string, csr *x509.CertificateRequest) ([]byte, error) {
	ca, caKey, err := p.load(CACert, CAKey)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, fmt.Errorf("pki: %w", err)
	}
	now := p.Now()
	tmpl := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: NodeUserPrefix + name, Organization: []string{NodesGroup}},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(leafLifetime), KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
		DNSNames:    []string{name}, IPAddresses: csr.IPAddresses}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, csr.PublicKey, caKey)
	if err != nil {
		return nil, fmt.Errorf("pki: sign node %s: %w", name, err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), nil
}
