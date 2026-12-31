package apiserver

import (
	"crypto/ecdsa"
	"errors"
	"fmt"
	"net/http"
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
}

// Users' extra fields a token adds, as Kubernetes'.
const (
	extraPodName      = "authentication.kubernetes.io/pod-name"
	extraPodUID       = "authentication.kubernetes.io/pod-uid"
	extraNodeName     = "authentication.kubernetes.io/node-name"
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
	s.saTokens = &c
	s.AddAuthenticator(tokenAuthenticator{s: s})
	s.AddAdmitter(serviceAccountAdmission{s: s})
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
	cfg := a.s.saTokens
	if peek, ok := satoken.Peek(tok); !ok || peek.Issuer != cfg.Issuer {
		return User{}, false, nil // not ours
	}
	c, err := satoken.Verify(&cfg.Key.PublicKey, tok)
	if err == nil {
		err = satoken.Validate(c, cfg.Issuer, cfg.Audiences, a.s.now())
	}
	if err != nil {
		return User{}, false, fmt.Errorf("invalid bearer token: %w", err)
	}
	sa, err := a.s.boundObjects(c)
	if err != nil {
		return User{}, false, fmt.Errorf("invalid bearer token: %w", err)
	}
	return tokenUser(c, sa), true, nil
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
	}
	return u
}
