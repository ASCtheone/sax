package pki

import (
	"crypto/ecdsa"
	"crypto/tls"
	"errors"
	"fmt"
	"os"
)

// CAKeyPEM is the CA's key: for another control-plane server only.
func (p *PKI) CAKeyPEM() ([]byte, error) {
	b, err := os.ReadFile(p.path(CAKey))
	if err != nil {
		return nil, fmt.Errorf("pki: %w", err)
	}
	return b, nil
}

// InstallCA writes a CA another control-plane server sent, its
// certificate and key (PEM), so that this one signs as it does. Ensure
// then issues this server's certificates under it. A different CA
// already here is an error: the server belongs to another cluster.
func (p *PKI) InstallCA(certPEM, keyPEM []byte) error {
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return fmt.Errorf("pki: the CA: %w", err)
	}
	if _, ok := pair.PrivateKey.(*ecdsa.PrivateKey); !ok || !pair.Leaf.IsCA {
		return errors.New("pki: the CA: not an ECDSA CA certificate and key")
	}
	if cur, err := os.ReadFile(p.path(CACert)); err == nil && string(cur) != string(certPEM) {
		return fmt.Errorf("pki: %s holds another CA: is this machine in another cluster?", p.Dir)
	}
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		return fmt.Errorf("pki: %w", err)
	}
	if err := writeFile(p.path(CAKey), keyPEM, 0o600); err != nil {
		return err
	}
	return writeFile(p.path(CACert), certPEM, 0o644)
}
