package join

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"
)

// Paths on the API server.
const (
	CAPath   = "/sax/v1/join/ca"
	SignPath = "/sax/v1/join"
)

// Node certificates' names, as Kubernetes' kubelets'.
const (
	NodeUserPrefix = "system:node:"
	NodesGroup     = "system:nodes"
	AdminGroup     = "system:masters"
)

// maxBody is the most a request may send.
const maxBody = 64 << 10

// Signer signs nodes' certificates with the cluster CA.
type Signer interface {
	// CAPEM is the CA's certificate.
	CAPEM() ([]byte, error)
	// SignNode is a certificate for node name with csr's key, IPs and
	// names (PEM).
	SignNode(name string, csr *x509.CertificateRequest) ([]byte, error)
}

// Request is what a node sends to be signed.
type Request struct {
	NodeName string `json:"nodeName"`
	CSR      string `json:"csr"` // PEM
}

// Response is its certificate and the CA, both PEM.
type Response struct {
	Certificate string `json:"certificate"`
	CA          string `json:"ca"`
}

// Handler serves CAPath to anyone and SignPath to a holder of a valid
// token, an admin, or a node for its own name.
func Handler(tokens *Tokens, s Signer, logf func(string, ...any)) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+CAPath, func(w http.ResponseWriter, _ *http.Request) {
		ca, err := s.CAPEM()
		if err != nil {
			http.Error(w, "no CA", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/x-pem-file")
		_, _ = w.Write(ca)
	})
	mux.HandleFunc("POST "+SignPath, func(w http.ResponseWriter, r *http.Request) {
		var req Request
		if err := json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(&req); err != nil {
			http.Error(w, "a join request is JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
		if errs := validation.IsDNS1123Subdomain(req.NodeName); len(errs) > 0 {
			http.Error(w, fmt.Sprintf("node name %q: %s", req.NodeName, strings.Join(errs, "; ")), http.StatusBadRequest)
			return
		}
		who, ok := allowed(r, req.NodeName, tokens)
		if !ok {
			http.Error(w, who, http.StatusUnauthorized)
			return
		}
		block, _ := pem.Decode([]byte(req.CSR))
		if block == nil || block.Type != "CERTIFICATE REQUEST" {
			http.Error(w, "csr: not a PEM certificate request", http.StatusBadRequest)
			return
		}
		csr, err := x509.ParseCertificateRequest(block.Bytes)
		if err == nil {
			err = csr.CheckSignature()
		}
		if err != nil {
			http.Error(w, "csr: "+err.Error(), http.StatusBadRequest)
			return
		}
		cert, err := s.SignNode(req.NodeName, csr)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		ca, err := s.CAPEM()
		if err != nil {
			http.Error(w, "no CA", http.StatusInternalServerError)
			return
		}
		logf("node %s: certificate signed for %s", req.NodeName, who)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(Response{Certificate: string(cert), CA: string(ca)})
	})
	return mux
}

// allowed is whether r may have a certificate for node, and who asked
// (or, when not, why).
func allowed(r *http.Request, node string, tokens *Tokens) (string, bool) {
	if r.TLS != nil && len(r.TLS.VerifiedChains) > 0 {
		c := r.TLS.VerifiedChains[0][0]
		switch {
		case containsString(c.Subject.Organization, AdminGroup):
			return "admin " + c.Subject.CommonName, true
		case c.Subject.CommonName == NodeUserPrefix+node:
			return "itself", true
		case strings.HasPrefix(c.Subject.CommonName, NodeUserPrefix):
			return fmt.Sprintf("%s may not have a certificate for node %s", c.Subject.CommonName, node), false
		}
	}
	auth, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return "a join token is required", false
	}
	tok, err := ParseToken(auth)
	if err != nil || !tokens.Valid(tok) {
		return "the join token is invalid or has expired", false
	}
	return "token " + tok.ID, true
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// CAHash is the CA's pin, as kubeadm's discovery-token-ca-cert-hash:
// sha256: and its public key's hex SHA-256.
func CAHash(caPEM []byte) (string, error) {
	block, _ := pem.Decode(caPEM)
	if block == nil {
		return "", errors.New("no CA certificate")
	}
	c, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(c.RawSubjectPublicKeyInfo)
	return "sha256:" + hex.EncodeToString(h[:]), nil
}

// Credentials are a node's: the CA, its certificate and its key (PEM).
type Credentials struct{ CA, Cert, Key []byte }

// TLSCertificate is the node's certificate and key.
func (c Credentials) TLSCertificate() (tls.Certificate, error) { return tls.X509KeyPair(c.Cert, c.Key) }

// Client asks a server for a node's certificate.
type Client struct {
	// Server is the API server's URL.
	Server string
	// HTTP is the client to use; nil: one that trusts only the CA,
	// fetched and checked against CAHash.
	HTTP *http.Client
	// Token and CAHash are what join needs without HTTP.
	Token, CAHash string
}

// Sign gets a certificate for node with its addresses and names.
func (c Client) Sign(ctx context.Context, node string, ips []net.IP, names []string) (Credentials, error) {
	hc, err := c.client(ctx)
	if err != nil {
		return Credentials{}, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return Credentials{}, err
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: NodeUserPrefix + node, Organization: []string{NodesGroup}}, IPAddresses: ips, DNSNames: names}, key)
	if err != nil {
		return Credentials{}, err
	}
	body, _ := json.Marshal(Request{NodeName: node, CSR: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}))})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(c.Server, "/")+SignPath, bytes.NewReader(body))
	if err != nil {
		return Credentials{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return Credentials{}, fmt.Errorf("join %s: %w", c.Server, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if resp.StatusCode != http.StatusOK {
		return Credentials{}, fmt.Errorf("join %s: %s: %s", c.Server, resp.Status, strings.TrimSpace(string(b)))
	}
	var out Response
	if err := json.Unmarshal(b, &out); err != nil {
		return Credentials{}, fmt.Errorf("join %s: %w", c.Server, err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return Credentials{}, err
	}
	creds := Credentials{CA: []byte(out.CA), Cert: []byte(out.Certificate), Key: pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})}
	if _, err := creds.TLSCertificate(); err != nil {
		return Credentials{}, fmt.Errorf("join %s: the certificate: %w", c.Server, err)
	}
	return creds, nil
}

// client is HTTP, or one that trusts only the CA CAHash pins.
func (c Client) client(ctx context.Context) (*http.Client, error) {
	if c.HTTP != nil {
		return c.HTTP, nil
	}
	ca, err := c.fetchCA(ctx)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca)
	return &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}, nil
}

// fetchCA gets the server's CA, unauthenticated, and checks it is the one
// CAHash names: nothing else is trusted until then.
func (c Client) fetchCA(ctx context.Context) ([]byte, error) {
	if !strings.HasPrefix(c.CAHash, "sha256:") {
		return nil, errors.New("the CA's hash is sha256:<hex> (sax k init printed it)")
	}
	hc := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}}} //nolint:gosec // checked against the pin below
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(c.Server, "/")+CAPath, nil)
	if err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("join %s: %w", c.Server, err)
	}
	defer resp.Body.Close()
	ca, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("join %s: the CA: %s", c.Server, resp.Status)
	}
	got, err := CAHash(ca)
	if err != nil {
		return nil, fmt.Errorf("join %s: the CA: %w", c.Server, err)
	}
	if !strings.EqualFold(got, c.CAHash) {
		return nil, fmt.Errorf("join %s: the server's CA is %s, not %s: is it the right server?", c.Server, got, c.CAHash)
	}
	return ca, nil
}
