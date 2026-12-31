package pki

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
)

// SAKey is the service-account signing key: every control-plane server
// signs and checks service account tokens with it, so they all hold the
// same one (made with the CA, sent with it when a server joins).
const SAKey = "sa.key"

// ensureSAKey makes the signing key, unless it is there.
func (p *PKI) ensureSAKey() error {
	if _, err := os.Stat(p.path(SAKey)); err == nil || !errors.Is(err, os.ErrNotExist) {
		return err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("pki: %w", err)
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return fmt.Errorf("pki: %w", err)
	}
	return writeFile(p.path(SAKey), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), 0o600)
}

// SAKeyPEM is the signing key: for another control-plane server only.
func (p *PKI) SAKeyPEM() ([]byte, error) {
	b, err := os.ReadFile(p.path(SAKey))
	if err != nil {
		return nil, fmt.Errorf("pki: %w", err)
	}
	return b, nil
}

// ServiceAccountKey is the signing key.
func (p *PKI) ServiceAccountKey() (*ecdsa.PrivateKey, error) {
	b, err := p.SAKeyPEM()
	if err != nil {
		return nil, err
	}
	return parseSAKey(b)
}

func parseSAKey(b []byte) (*ecdsa.PrivateKey, error) {
	block, _ := pem.Decode(b)
	if block == nil {
		return nil, errors.New("pki: the service-account key: no PEM")
	}
	key, err := x509.ParseECPrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("pki: the service-account key: %w", err)
	}
	return key, nil
}

// InstallSAKey writes the signing key another control-plane server
// sent. A different key already here is an error, as for the CA.
func (p *PKI) InstallSAKey(keyPEM []byte) error {
	if _, err := parseSAKey(keyPEM); err != nil {
		return err
	}
	if cur, err := os.ReadFile(p.path(SAKey)); err == nil && !bytes.Equal(cur, keyPEM) {
		return fmt.Errorf("pki: %s holds another service-account key: is this machine in another cluster?", p.Dir)
	}
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		return fmt.Errorf("pki: %w", err)
	}
	return writeFile(p.path(SAKey), keyPEM, 0o600)
}
