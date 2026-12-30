package cli

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"k8s.io/client-go/rest"

	"github.com/asc/sax/kube/internal/join"
	"github.com/asc/sax/kube/internal/pki"
)

// The node's certificate and key, in the agent's data directory.
const (
	nodeCertFile = "node.crt"
	nodeKeyFile  = "node.key"
)

// renewNodeCertBefore is how long before it ends the node's certificate is
// renewed.
const renewNodeCertBefore = 30 * 24 * time.Hour

// nodeCert is the node's certificate from the cluster CA, for its name
// and ip: the one in dir while it is good, else a new one the API server
// signs, asked for with the kubeconfig's credentials.
func nodeCert(ctx context.Context, conf *rest.Config, cas *x509.CertPool, dir, name, ip string, now time.Time) (*tls.Certificate, error) {
	certPath, keyPath := filepath.Join(dir, nodeCertFile), filepath.Join(dir, nodeKeyFile)
	if c, err := tls.LoadX509KeyPair(certPath, keyPath); err == nil && nodeCertGood(c.Leaf, cas, name, ip, now) {
		return &c, nil
	}
	hc, err := rest.HTTPClientFor(conf)
	if err != nil {
		return nil, err
	}
	var ips []net.IP
	if p := net.ParseIP(ip); p != nil {
		ips = append(ips, p)
	}
	creds, err := join.Client{Server: conf.Host, HTTP: hc}.Sign(ctx, name, ips, nil)
	if err != nil {
		return nil, fmt.Errorf("the node's certificate: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := pki.WriteFile(keyPath, creds.Key, 0o600); err != nil {
		return nil, err
	}
	if err := pki.WriteFile(certPath, creds.Cert, 0o644); err != nil {
		return nil, err
	}
	c, err := creds.TLSCertificate()
	return &c, err
}

// nodeCertGood is whether c is the CA's, for name and ip, and not due.
func nodeCertGood(c *x509.Certificate, cas *x509.CertPool, name, ip string, now time.Time) bool {
	if c == nil || now.Add(renewNodeCertBefore).After(c.NotAfter) || c.Subject.CommonName != join.NodeUserPrefix+name {
		return false
	}
	host := name
	if ip != "" {
		host = ip
	}
	_, err := c.Verify(x509.VerifyOptions{Roots: cas, DNSName: host, CurrentTime: now,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
	return err == nil
}
