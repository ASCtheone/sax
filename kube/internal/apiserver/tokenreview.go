package apiserver

import (
	"context"
	"slices"

	authenticationv1 "k8s.io/api/authentication/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

func init() {
	register(func() *resource {
		return review(authenticationv1.SchemeGroupVersion.WithKind("TokenReview"), false,
			func() runtime.Object { return &authenticationv1.TokenReview{} }, tokenReview)
	})
}

// tokenReview says whose a bearer token is, for webhook authenticators
// and proxies in front of a pod (kube-rbac-proxy): the service account
// tokens this control plane issued, for the audiences asked (default:
// the API's).
func tokenReview(_ context.Context, s *Server, t target, obj runtime.Object) error {
	r := obj.(*authenticationv1.TokenReview)
	if r.Spec.Token == "" {
		return apierrors.NewInvalid(t.res.gvk.GroupKind(), "", field.ErrorList{field.Required(field.NewPath("spec", "token"), "")})
	}
	r.Status = s.reviewToken(r.Spec.Token, r.Spec.Audiences)
	return nil
}

func (s *Server) reviewToken(tok string, audiences []string) authenticationv1.TokenReviewStatus {
	if s.saTokens == nil {
		return authenticationv1.TokenReviewStatus{Error: "service account tokens are not enabled"}
	}
	u, auds, ok, err := s.authenticateToken(tok, audiences)
	switch {
	case err != nil:
		return authenticationv1.TokenReviewStatus{Error: err.Error()}
	case !ok:
		return authenticationv1.TokenReviewStatus{Error: "not a token this cluster issued"}
	}
	groups := slices.Clone(u.Groups)
	if !slices.Contains(groups, GroupAuthenticated) {
		groups = append(groups, GroupAuthenticated)
	}
	info := authenticationv1.UserInfo{Username: u.Name, UID: u.UID, Groups: groups}
	if len(u.Extra) > 0 {
		info.Extra = map[string]authenticationv1.ExtraValue{}
		for k, v := range u.Extra {
			info.Extra[k] = authenticationv1.ExtraValue(slices.Clone(v))
		}
	}
	return authenticationv1.TokenReviewStatus{Authenticated: true, User: info, Audiences: auds}
}
