// Package satoken is Kubernetes' service account tokens: JWTs signed
// with ES256 by the control plane's service-account key, carrying the
// account, and the pod or secret they are bound to, in the
// "kubernetes.io" claim, as Kubernetes' bound tokens do.
package satoken

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"time"
)

// Claims are a token's claims.
type Claims struct {
	Issuer     string     `json:"iss"`
	Subject    string     `json:"sub"`
	Audience   []string   `json:"aud"`
	Expiry     int64      `json:"exp"`
	IssuedAt   int64      `json:"iat"`
	NotBefore  int64      `json:"nbf"`
	ID         string     `json:"jti,omitempty"`
	Kubernetes Kubernetes `json:"kubernetes.io"`
}

// Kubernetes is the "kubernetes.io" claim: the account, and what the
// token is bound to.
type Kubernetes struct {
	Namespace      string `json:"namespace"`
	ServiceAccount Ref    `json:"serviceaccount"`
	Pod            *Ref   `json:"pod,omitempty"`
	Secret         *Ref   `json:"secret,omitempty"`
	Node           *Ref   `json:"node,omitempty"`
}

// Ref names an object.
type Ref struct {
	Name string `json:"name"`
	UID  string `json:"uid,omitempty"`
}

type header struct {
	Alg string `json:"alg"`
	Typ string `json:"typ,omitempty"`
	Kid string `json:"kid,omitempty"`
}

// clockSkew is how far nbf and exp are let slip.
const clockSkew = time.Minute

var enc = base64.RawURLEncoding

// KeyID is the key's id in tokens' headers: a hash of its public key,
// as Kubernetes makes it.
func KeyID(pub *ecdsa.PublicKey) string {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(der)
	return enc.EncodeToString(sum[:])
}

// Sign is c as a JWT signed with key (ES256).
func Sign(key *ecdsa.PrivateKey, c Claims) (string, error) {
	h, err := json.Marshal(header{Alg: "ES256", Typ: "JWT", Kid: KeyID(&key.PublicKey)})
	if err != nil {
		return "", err
	}
	p, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	signed := enc.EncodeToString(h) + "." + enc.EncodeToString(p)
	sum := sha256.Sum256([]byte(signed))
	r, s, err := ecdsa.Sign(rand.Reader, key, sum[:])
	if err != nil {
		return "", fmt.Errorf("satoken: sign: %w", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signed + "." + enc.EncodeToString(sig), nil
}

// Peek is a token's claims, unverified: to tell whose token it is.
func Peek(token string) (Claims, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return Claims{}, false
	}
	var c Claims
	b, err := enc.DecodeString(parts[1])
	if err != nil || json.Unmarshal(b, &c) != nil {
		return Claims{}, false
	}
	return c, true
}

// Verify is a token's claims once its ES256 signature by pub checks.
func Verify(pub *ecdsa.PublicKey, token string) (Claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return Claims{}, errors.New("satoken: not a JWT")
	}
	var h header
	hb, err := enc.DecodeString(parts[0])
	if err != nil || json.Unmarshal(hb, &h) != nil {
		return Claims{}, errors.New("satoken: a bad header")
	}
	if h.Alg != "ES256" {
		return Claims{}, fmt.Errorf("satoken: algorithm %q, not ES256", h.Alg)
	}
	sig, err := enc.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		return Claims{}, errors.New("satoken: a bad signature")
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r, s := new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])
	if !ecdsa.Verify(pub, sum[:], r, s) {
		return Claims{}, errors.New("satoken: the signature doesn't check")
	}
	c, ok := Peek(token)
	if !ok {
		return Claims{}, errors.New("satoken: bad claims")
	}
	return c, nil
}

// Validate checks c's issuer, times (at now) and audiences (one of
// audiences), and that it names a service account.
func Validate(c Claims, issuer string, audiences []string, now time.Time) error {
	switch {
	case c.Issuer != issuer:
		return fmt.Errorf("satoken: issued by %q", c.Issuer)
	case c.Expiry == 0 || now.After(time.Unix(c.Expiry, 0).Add(clockSkew)):
		return errors.New("satoken: the token has expired")
	case c.NotBefore != 0 && now.Add(clockSkew).Before(time.Unix(c.NotBefore, 0)):
		return errors.New("satoken: the token isn't valid yet")
	case !slices.ContainsFunc(c.Audience, func(a string) bool { return slices.Contains(audiences, a) }):
		return errors.New("satoken: the token is for other audiences")
	case c.Kubernetes.Namespace == "" || c.Kubernetes.ServiceAccount.Name == "":
		return errors.New("satoken: the token names no service account")
	}
	return nil
}
