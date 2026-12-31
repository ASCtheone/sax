package apiserver

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"

	"github.com/asc/sax/kube/internal/satoken"
)

// legacyTokenAdmission fills Secrets of type
// kubernetes.io/service-account-token with a token for their account,
// the cluster's CA and their namespace, as Kubernetes' token controller
// does (here as they are written, not after). One whose account is
// missing stays empty; the controllers' token cleanup deletes it.
type legacyTokenAdmission struct{ s *Server }

func (a legacyTokenAdmission) Mutate(_ context.Context, req AdmissionRequest) (runtime.Object, error) {
	if req.Resource.Group != "" || req.Resource.Resource != "secrets" || req.Subresource != "" || req.Object == nil {
		return nil, nil
	}
	sec, ok := req.Object.(*corev1.Secret)
	if !ok || sec.Type != corev1.SecretTypeServiceAccountToken {
		return nil, nil
	}
	name := sec.Annotations[corev1.ServiceAccountNameKey]
	if name == "" {
		return nil, apierrors.NewInvalid(corev1.SchemeGroupVersion.WithKind("Secret").GroupKind(), sec.Name, field.ErrorList{
			field.Required(field.NewPath("metadata", "annotations").Key(corev1.ServiceAccountNameKey), "")})
	}
	if len(sec.Data[corev1.ServiceAccountTokenKey]) > 0 {
		return nil, nil
	}
	obj, err := a.s.getStored(a.s.byGV[corev1.SchemeGroupVersion]["serviceaccounts"], sec.Namespace, name)
	if err != nil {
		return nil, nil // no account (yet): left for the cleanup
	}
	sa := obj.(*corev1.ServiceAccount)
	if uid := sec.Annotations[corev1.ServiceAccountUIDKey]; uid != "" && uid != string(sa.UID) {
		return nil, nil // another account of that name's
	}
	cfg := a.s.saTokens
	tok, err := satoken.SignLegacy(cfg.Key, satoken.LegacyClaims{Issuer: satoken.LegacyIssuer,
		Subject: serviceAccountPrefix + sec.Namespace + ":" + name, Namespace: sec.Namespace, SecretName: sec.Name,
		ServiceAccountName: name, ServiceAccountUID: string(sa.UID)})
	if err != nil {
		return nil, apierrors.NewInternalError(err)
	}
	out := sec.DeepCopy()
	if out.Annotations == nil {
		out.Annotations = map[string]string{}
	}
	out.Annotations[corev1.ServiceAccountUIDKey] = string(sa.UID)
	if out.Data == nil {
		out.Data = map[string][]byte{}
	}
	out.Data[corev1.ServiceAccountTokenKey] = []byte(tok)
	out.Data[corev1.ServiceAccountNamespaceKey] = []byte(sec.Namespace)
	if len(cfg.CA) > 0 {
		out.Data[corev1.ServiceAccountRootCAKey] = cfg.CA
	}
	return out, nil
}

func (legacyTokenAdmission) Validate(context.Context, AdmissionRequest) error { return nil }

// legacyTokenUser is the account of a legacy token: signed by one of the
// control plane's keys, and still the token of a Secret of its account,
// which still exists.
func (s *Server) legacyTokenUser(tok string) (User, error) {
	bad := func(err error) (User, error) { return User{}, fmt.Errorf("invalid bearer token: %w", err) }
	pub := s.saTokens.keys.lookup(satoken.KeyIDOf(tok))
	if pub == nil {
		return bad(errors.New("signed with an unknown key"))
	}
	c, err := satoken.VerifyLegacy(pub, tok)
	if err != nil {
		return bad(err)
	}
	core := s.byGV[corev1.SchemeGroupVersion]
	obj, err := s.getStored(core["secrets"], c.Namespace, c.SecretName)
	if err != nil {
		return bad(fmt.Errorf("the token's secret: %w", err))
	}
	sec := obj.(*corev1.Secret)
	if sec.Type != corev1.SecretTypeServiceAccountToken || sec.Annotations[corev1.ServiceAccountNameKey] != c.ServiceAccountName ||
		subtle.ConstantTimeCompare(sec.Data[corev1.ServiceAccountTokenKey], []byte(tok)) != 1 {
		return bad(errors.New("the token is no longer its secret's"))
	}
	obj, err = s.getStored(core["serviceaccounts"], c.Namespace, c.ServiceAccountName)
	if err != nil {
		return bad(fmt.Errorf("the token's service account: %w", err))
	}
	sa := obj.(*corev1.ServiceAccount)
	if string(sa.UID) != c.ServiceAccountUID {
		return bad(errors.New("the token's service account was replaced"))
	}
	return User{Name: serviceAccountPrefix + c.Namespace + ":" + sa.Name, UID: string(sa.UID),
		Groups: []string{"system:serviceaccounts", "system:serviceaccounts:" + c.Namespace}}, nil
}
