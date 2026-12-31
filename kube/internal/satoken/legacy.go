package satoken

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
)

// LegacyIssuer is the issuer of the tokens in service-account-token
// Secrets, as Kubernetes' legacy tokens have it.
const LegacyIssuer = "kubernetes/serviceaccount"

// LegacyClaims are a legacy (Secret-held, never expiring) token's
// claims, Kubernetes' flat ones.
type LegacyClaims struct {
	Issuer             string `json:"iss"`
	Subject            string `json:"sub"`
	Namespace          string `json:"kubernetes.io/serviceaccount/namespace"`
	SecretName         string `json:"kubernetes.io/serviceaccount/secret.name"`
	ServiceAccountName string `json:"kubernetes.io/serviceaccount/service-account.name"`
	ServiceAccountUID  string `json:"kubernetes.io/serviceaccount/service-account.uid"`
}

// SignLegacy is c as a JWT signed with key (ES256).
func SignLegacy(key *ecdsa.PrivateKey, c LegacyClaims) (string, error) { return signJSON(key, c) }

// VerifyLegacy is a legacy token's claims once its signature by pub
// checks and it names a secret and its account.
func VerifyLegacy(pub *ecdsa.PublicKey, token string) (LegacyClaims, error) {
	if err := verifySignature(pub, token); err != nil {
		return LegacyClaims{}, err
	}
	var c LegacyClaims
	parts := strings.Split(token, ".")
	b, err := enc.DecodeString(parts[1])
	if err != nil || json.Unmarshal(b, &c) != nil {
		return LegacyClaims{}, errors.New("satoken: bad claims")
	}
	if c.Issuer != LegacyIssuer || c.Namespace == "" || c.SecretName == "" || c.ServiceAccountName == "" {
		return LegacyClaims{}, errors.New("satoken: not a legacy service account token")
	}
	return c, nil
}

// KeyIDOf is the key id in a token's header, unverified: to pick the
// key that checks it.
func KeyIDOf(token string) string {
	h, _, _ := strings.Cut(token, ".")
	var hd header
	b, err := enc.DecodeString(h)
	if err != nil || json.Unmarshal(b, &hd) != nil {
		return ""
	}
	return hd.Kid
}

// verifySignature checks token's ES256 signature by pub.
func verifySignature(pub *ecdsa.PublicKey, token string) error {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return errors.New("satoken: not a JWT")
	}
	var h header
	hb, err := enc.DecodeString(parts[0])
	if err != nil || json.Unmarshal(hb, &h) != nil {
		return errors.New("satoken: a bad header")
	}
	if h.Alg != "ES256" {
		return fmt.Errorf("satoken: algorithm %q, not ES256", h.Alg)
	}
	sig, err := enc.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		return errors.New("satoken: a bad signature")
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r, s := new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])
	if !ecdsa.Verify(pub, sum[:], r, s) {
		return errors.New("satoken: the signature doesn't check")
	}
	return nil
}
