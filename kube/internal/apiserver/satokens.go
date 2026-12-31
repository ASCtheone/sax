package apiserver

import (
	"crypto/ecdsa"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"

	"github.com/asc/sax/kube/internal/satoken"
)

// DefaultIssuer is the tokens' issuer, and the API's audience, as
// kubeadm's clusters have it.
const DefaultIssuer = "https://kubernetes.default.svc.cluster.local"

// ServiceAccountTokens is how the server issues and checks service
// account tokens: the control plane's signing key (every server's the
// same), the issuer, and the audiences the API accepts (default: the
// issuer).
type ServiceAccountTokens struct {
	Key       *ecdsa.PrivateKey
	Issuer    string
	Audiences []string
	// JWKSURI is the discovery document's jwks_uri ("": under Issuer).
	JWKSURI string
	// CA is the cluster's CA (PEM), for legacy token Secrets' ca.crt.
	CA []byte

	keys *keySet // every server's public key
}

// Users' extra fields a token adds, as Kubernetes'.
const (
	extraPodName      = "authentication.kubernetes.io/pod-name"
	extraPodUID       = "authentication.kubernetes.io/pod-uid"
	extraNodeName     = "authentication.kubernetes.io/node-name"
	extraNodeUID      = "authentication.kubernetes.io/node-uid"
	extraCredentialID = "authentication.kubernetes.io/credential-id"
)

// EnableServiceAccountTokens turns tokens on (before the server serves):
// the serviceaccounts/token subresource issues them, bearer tokens
// authenticate as their account, and pods get one mounted.
func (s *Server) EnableServiceAccountTokens(c ServiceAccountTokens) error {
	if c.Key == nil {
		return errors.New("service account tokens need a signing key")
	}
	if c.Issuer == "" {
		c.Issuer = DefaultIssuer
	}
	if len(c.Audiences) == 0 {
		c.Audiences = []string{c.Issuer}
	}
	if u, err := url.Parse(c.JWKSURI); c.JWKSURI != "" && (err != nil || u.Scheme != "https" || u.Host == "") {
		return fmt.Errorf("the service account JWKS URI %q is not an https URL", c.JWKSURI)
	}
	c.keys = newKeySet(s.st, &c.Key.PublicKey, s.now)
	if err := c.keys.publish(); err != nil {
		return err
	}
	s.saTokens = &c
	s.AddAuthenticator(tokenAuthenticator{s: s})
	s.AddAdmitter(serviceAccountAdmission{s: s})
	s.AddAdmitter(legacyTokenAdmission{s: s})
	return nil
}

// tokenAuthenticator authenticates bearer tokens this control plane
// issued: signed with its key, current, for the API, and naming an
// account (and pod or secret) that still exists.
type tokenAuthenticator struct{ s *Server }

func (a tokenAuthenticator) Authenticate(r *http.Request) (User, bool, error) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return User{}, false, nil
	}
	u, _, ok, err := a.s.authenticateToken(tok, nil)
	return u, ok, err
}

// authenticateToken is the user of a service account token, and the
// audiences (of those asked for; none: the API's) it is good for. ok is
// false for a token this control plane didn't issue.
func (s *Server) authenticateToken(tok string, audiences []string) (u User, auds []string, ok bool, err error) {
	cfg := s.saTokens
	if len(audiences) == 0 {
		audiences = cfg.Audiences
	}
	peek, ok := satoken.Peek(tok)
	switch {
	case !ok:
		return User{}, nil, false, nil
	case peek.Issuer == satoken.LegacyIssuer:
		// legacy tokens carry no audience: they are for the API alone
		auds = intersect(audiences, cfg.Audiences)
		if len(auds) == 0 {
			return User{}, nil, true, errors.New("invalid bearer token: a legacy token is for the API alone")
		}
		u, err := s.legacyTokenUser(tok)
		return u, auds, true, err
	case peek.Issuer != cfg.Issuer:
		return User{}, nil, false, nil // not ours
	}
	c, err := s.verifyToken(tok)
	if err == nil {
		err = satoken.Validate(c, cfg.Issuer, audiences, s.now())
	}
	if err != nil {
		return User{}, nil, true, fmt.Errorf("invalid bearer token: %w", err)
	}
	sa, err := s.boundObjects(c)
	if err != nil {
		return User{}, nil, true, fmt.Errorf("invalid bearer token: %w", err)
	}
	return tokenUser(c, sa), intersect(audiences, c.Audience), true, nil
}

// verifyToken checks tok with the key its header names: any control-plane
// server's.
func (s *Server) verifyToken(tok string) (satoken.Claims, error) {
	pub := s.saTokens.keys.lookup(satoken.KeyIDOf(tok))
	if pub == nil {
		return satoken.Claims{}, errors.New("signed with an unknown key")
	}
	return satoken.Verify(pub, tok)
}

func intersect(a, b []string) []string {
	var out []string
	for _, x := range a {
		if slices.Contains(b, x) && !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}

// boundObjects checks the token's account, and the object it is bound
// to, still exist as they were when it was issued.
func (s *Server) boundObjects(c satoken.Claims) (*corev1.ServiceAccount, error) {
	k := c.Kubernetes
	obj, err := s.getStored(s.byGV[corev1.SchemeGroupVersion]["serviceaccounts"], k.Namespace, k.ServiceAccount.Name)
	if err != nil {
		return nil, fmt.Errorf("service account %s/%s: %w", k.Namespace, k.ServiceAccount.Name, err)
	}
	sa := obj.(*corev1.ServiceAccount)
	if string(sa.UID) != k.ServiceAccount.UID {
		return nil, fmt.Errorf("service account %s/%s was replaced", k.Namespace, sa.Name)
	}
	for plural, ref := range map[string]*satoken.Ref{"pods": k.Pod, "secrets": k.Secret} {
		if ref == nil {
			continue
		}
		obj, err := s.getStored(s.byGV[corev1.SchemeGroupVersion][plural], k.Namespace, ref.Name)
		if err != nil {
			return nil, fmt.Errorf("the token's %s: %w", strings.TrimSuffix(plural, "s"), err)
		}
		if m, err := meta.Accessor(obj); err != nil || string(m.GetUID()) != ref.UID {
			return nil, fmt.Errorf("the token's %s %s was replaced", strings.TrimSuffix(plural, "s"), ref.Name)
		}
	}
	return sa, nil
}

func tokenUser(c satoken.Claims, sa *corev1.ServiceAccount) User {
	ns := c.Kubernetes.Namespace
	u := User{Name: serviceAccountPrefix + ns + ":" + sa.Name, UID: string(sa.UID),
		Groups: []string{"system:serviceaccounts", "system:serviceaccounts:" + ns}, Extra: map[string][]string{}}
	if c.ID != "" {
		u.Extra[extraCredentialID] = []string{"JTI=" + c.ID}
	}
	if p := c.Kubernetes.Pod; p != nil {
		u.Extra[extraPodName], u.Extra[extraPodUID] = []string{p.Name}, []string{p.UID}
	}
	if n := c.Kubernetes.Node; n != nil {
		u.Extra[extraNodeName] = []string{n.Name}
		if n.UID != "" {
			u.Extra[extraNodeUID] = []string{n.UID}
		}
	}
	return u
}
