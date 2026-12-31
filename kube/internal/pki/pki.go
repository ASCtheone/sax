// Package pki is sax k's certificates: a cluster CA, the API server's
// serving certificate, and the admin's client certificate, which kubectl
// uses through a kubeconfig. They live in one directory and are renewed
// before they expire.
package pki

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// Files in the directory.
const (
	CACert     = "ca.crt"
	CAKey      = "ca.key"
	ServerCert = "server.crt"
	ServerKey  = "server.key"
	AdminCert  = "admin.crt"
	AdminKey   = "admin.key"
)

// Lifetimes, and how long before the end a certificate is renewed.
const (
	caLifetime   = 10 * 365 * 24 * time.Hour
	leafLifetime = 365 * 24 * time.Hour
	renewBefore  = 30 * 24 * time.Hour
)

// APIServerNames are names every API server's certificate holds, as
// Kubernetes' do: the kubernetes service's. A client that fails over
// between servers checks for one of them.
var APIServerNames = []string{"kubernetes", "kubernetes.default", "kubernetes.default.svc", "kubernetes.default.svc.cluster.local"}

// AdminGroup is the admin certificate's group: Kubernetes' superusers.
const AdminGroup = "system:masters"

// PKI is the certificates in Dir.
type PKI struct {
	Dir string
	Now func() time.Time
}

// New is the PKI in dir.
func New(dir string) *PKI { return &PKI{Dir: dir, Now: time.Now} }

func (p *PKI) path(name string) string { return filepath.Join(p.Dir, name) }

// Ensure creates or renews what is missing or due: the CA, the server
// certificate for hosts (names and IPs, with localhost added), and the
// admin's.
func (p *PKI) Ensure(hosts []string) error {
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		return fmt.Errorf("pki: %w", err)
	}
	ca, caKey, err := p.ensureCA()
	if err != nil {
		return err
	}
	if err := p.ensureSAKey(); err != nil {
		return err
	}
	hosts = append(append(slices.Clone(hosts), "localhost", "127.0.0.1", "::1"), APIServerNames...)
	slices.Sort(hosts)
	hosts = slices.Compact(hosts)
	server := &x509.Certificate{Subject: pkix.Name{CommonName: "sax-k-server"},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	for _, h := range hosts {
		if ip := net.ParseIP(h); ip != nil {
			server.IPAddresses = append(server.IPAddresses, ip)
		} else if h != "" {
			server.DNSNames = append(server.DNSNames, h)
		}
	}
	if err := p.ensureLeaf(ServerCert, ServerKey, server, ca, caKey, func(c *x509.Certificate) bool {
		for _, h := range hosts {
			if h != "" && c.VerifyHostname(h) != nil {
				return false
			}
		}
		return true
	}); err != nil {
		return err
	}
	admin := &x509.Certificate{Subject: pkix.Name{CommonName: "sax-k-admin", Organization: []string{AdminGroup}},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	return p.ensureLeaf(AdminCert, AdminKey, admin, ca, caKey, nil)
}

func (p *PKI) ensureCA() (*x509.Certificate, *ecdsa.PrivateKey, error) {
	cert, key, err := p.load(CACert, CAKey)
	if err == nil && p.Now().Add(renewBefore).Before(cert.NotAfter) {
		return cert, key, nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	tmpl := &x509.Certificate{Subject: pkix.Name{CommonName: "sax-k-ca"}, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature | x509.KeyUsageCRLSign}
	return p.issue(CACert, CAKey, tmpl, caLifetime, nil, nil)
}

// ensureLeaf issues tmpl unless the current one is signed by ca, isn't
// due, and passes ok.
func (p *PKI) ensureLeaf(certName, keyName string, tmpl, ca *x509.Certificate, caKey *ecdsa.PrivateKey, ok func(*x509.Certificate) bool) error {
	cert, _, err := p.load(certName, keyName)
	if err == nil && cert.CheckSignatureFrom(ca) == nil && p.Now().Add(renewBefore).Before(cert.NotAfter) && (ok == nil || ok(cert)) {
		return nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	tmpl.KeyUsage = x509.KeyUsageDigitalSignature
	_, _, err = p.issue(certName, keyName, tmpl, leafLifetime, ca, caKey)
	return err
}

// issue makes a key and a certificate from tmpl, signed by parent (nil:
// itself), and writes them.
func (p *PKI) issue(certName, keyName string, tmpl *x509.Certificate, life time.Duration, parent *x509.Certificate, parentKey *ecdsa.PrivateKey) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("pki: %w", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, nil, fmt.Errorf("pki: %w", err)
	}
	now := p.Now()
	tmpl.SerialNumber = serial
	tmpl.NotBefore, tmpl.NotAfter = now.Add(-time.Hour), now.Add(life)
	if parent == nil {
		parent, parentKey = tmpl, key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, parentKey)
	if err != nil {
		return nil, nil, fmt.Errorf("pki: issue %s: %w", certName, err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, nil, fmt.Errorf("pki: %w", err)
	}
	if err := writeFile(p.path(keyName), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		return nil, nil, err
	}
	if err := writeFile(p.path(certName), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		return nil, nil, err
	}
	cert, err := x509.ParseCertificate(der)
	return cert, key, err
}

// load reads a certificate and its key.
func (p *PKI) load(certName, keyName string) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	pair, err := tls.LoadX509KeyPair(p.path(certName), p.path(keyName))
	if err != nil {
		if _, statErr := os.Stat(p.path(certName)); errors.Is(statErr, os.ErrNotExist) {
			return nil, nil, statErr
		}
		return nil, nil, fmt.Errorf("pki: load %s: %w", certName, err)
	}
	key, ok := pair.PrivateKey.(*ecdsa.PrivateKey)
	if !ok {
		return nil, nil, fmt.Errorf("pki: %s is not an ECDSA key", keyName)
	}
	return pair.Leaf, key, nil
}

// ServerTLS is the API server's TLS configuration: its certificate, and
// client certificates checked against the CA when given.
func (p *PKI) ServerTLS() (*tls.Config, error) {
	pair, err := tls.LoadX509KeyPair(p.path(ServerCert), p.path(ServerKey))
	if err != nil {
		return nil, fmt.Errorf("pki: %w", err)
	}
	pool, err := p.caPool()
	if err != nil {
		return nil, err
	}
	return &tls.Config{Certificates: []tls.Certificate{pair}, ClientCAs: pool,
		ClientAuth: tls.VerifyClientCertIfGiven, MinVersion: tls.VersionTLS12}, nil
}

// AdminTLS is a client TLS configuration with the admin's certificate.
func (p *PKI) AdminTLS() (*tls.Config, error) {
	pair, err := tls.LoadX509KeyPair(p.path(AdminCert), p.path(AdminKey))
	if err != nil {
		return nil, fmt.Errorf("pki: %w", err)
	}
	pool, err := p.caPool()
	if err != nil {
		return nil, err
	}
	return &tls.Config{Certificates: []tls.Certificate{pair}, RootCAs: pool, MinVersion: tls.VersionTLS12}, nil
}

func (p *PKI) caPool() (*x509.CertPool, error) {
	b, err := os.ReadFile(p.path(CACert))
	if err != nil {
		return nil, fmt.Errorf("pki: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(b) {
		return nil, fmt.Errorf("pki: no certificate in %s", CACert)
	}
	return pool, nil
}

// Kubeconfig is a kubeconfig for the admin, for the server at url.
func (p *PKI) Kubeconfig(url string) ([]byte, error) {
	var data [3]string
	for i, f := range []string{CACert, AdminCert, AdminKey} {
		b, err := os.ReadFile(p.path(f))
		if err != nil {
			return nil, fmt.Errorf("pki: %w", err)
		}
		data[i] = base64.StdEncoding.EncodeToString(b)
	}
	return fmt.Appendf(nil, `apiVersion: v1
kind: Config
clusters:
- name: sax-k
  cluster:
    server: %s
    certificate-authority-data: %s
users:
- name: sax-k-admin
  user:
    client-certificate-data: %s
    client-key-data: %s
contexts:
- name: sax-k
  context:
    cluster: sax-k
    user: sax-k-admin
current-context: sax-k
`, url, data[0], data[1], data[2]), nil
}

// writeFile writes b to path atomically, with mode perm.
func writeFile(path string, b []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-"+filepath.Base(path))
	if err != nil {
		return fmt.Errorf("pki: %w", err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return fmt.Errorf("pki: %w", err)
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return fmt.Errorf("pki: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("pki: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("pki: %w", err)
	}
	return nil
}

// WriteFile writes b to path atomically, with mode perm (a kubeconfig).
func WriteFile(path string, b []byte, perm os.FileMode) error { return writeFile(path, b, perm) }
