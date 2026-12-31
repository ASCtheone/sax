package apiserver

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/asc/sax/kube/internal/satoken"
)

// Service-account issuer discovery's paths, as Kubernetes serves them,
// so that others (a cloud's workload identity, conformance) can check
// the cluster's tokens.
const (
	OIDCConfigPath = "/.well-known/openid-configuration"
	JWKSPath       = "/openid/v1/jwks"
)

type oidcConfig struct {
	Issuer        string   `json:"issuer"`
	JWKSURI       string   `json:"jwks_uri"`
	ResponseTypes []string `json:"response_types_supported"`
	SubjectTypes  []string `json:"subject_types_supported"`
	SigningAlgs   []string `json:"id_token_signing_alg_values_supported"`
}

type jwk struct {
	Use string `json:"use"`
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Crv string `json:"crv"`
	Alg string `json:"alg"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

// jwksURI is where the keys are: as configured, else under the issuer
// (which, by default, is the kubernetes service's name: pods reach it).
func (c *ServiceAccountTokens) jwksURI() string {
	if c.JWKSURI != "" {
		return c.JWKSURI
	}
	return strings.TrimSuffix(c.Issuer, "/") + JWKSPath
}

func (s *Server) serveOIDCConfig(w http.ResponseWriter, _ *http.Request) {
	c := s.saTokens
	if c == nil {
		writeStatus(w, apierrors.NewNotFound(schema.GroupResource{}, ""))
		return
	}
	writeJSON(w, http.StatusOK, oidcConfig{Issuer: c.Issuer, JWKSURI: c.jwksURI(), ResponseTypes: []string{"id_token"},
		SubjectTypes: []string{"public"}, SigningAlgs: []string{"ES256"}})
}

// serveJWKS is every control-plane server's key that verifies tokens.
func (s *Server) serveJWKS(w http.ResponseWriter, _ *http.Request) {
	c := s.saTokens
	if c == nil {
		writeStatus(w, apierrors.NewNotFound(schema.GroupResource{}, ""))
		return
	}
	keys, err := c.keys.all()
	if err != nil {
		writeStatus(w, apierrors.NewInternalError(err))
		return
	}
	set := struct {
		Keys []jwk `json:"keys"`
	}{Keys: make([]jwk, 0, len(keys))}
	enc := base64.RawURLEncoding
	for _, k := range keys {
		x, y := make([]byte, 32), make([]byte, 32)
		k.X.FillBytes(x)
		k.Y.FillBytes(y)
		set.Keys = append(set.Keys, jwk{Use: "sig", Kty: "EC", Kid: satoken.KeyID(k), Crv: "P-256", Alg: "ES256",
			X: enc.EncodeToString(x), Y: enc.EncodeToString(y)})
	}
	b, err := json.Marshal(set)
	if err != nil {
		writeStatus(w, apierrors.NewInternalError(err))
		return
	}
	w.Header().Set("Content-Type", "application/jwk-set+json")
	_, _ = w.Write(b)
}
