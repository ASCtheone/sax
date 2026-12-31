package apiserver

import (
	"fmt"
	"net/http"
	"net/textproto"
	"slices"
	"strings"

	authenticationv1 "k8s.io/api/authentication/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// Impersonation headers, as kubectl --as and --as-group send them.
const (
	impersonateUser        = authenticationv1.ImpersonateUserHeader
	impersonateGroup       = authenticationv1.ImpersonateGroupHeader
	impersonateUID         = authenticationv1.ImpersonateUIDHeader
	impersonateExtraPrefix = authenticationv1.ImpersonateUserExtraHeaderPrefix
	serviceAccountPrefix   = "system:serviceaccount:"
)

// impersonation serves a request that asks to act as another user as
// that user, once the authorizer lets the requester impersonate it (the
// impersonate verb on users, groups, serviceaccounts, uids and
// userextras), as Kubernetes does.
func (s *Server) impersonation(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want, asked, err := impersonated(r)
		if err != nil || !asked {
			if err != nil {
				writeStatus(w, err)
				return
			}
			h.ServeHTTP(w, r)
			return
		}
		u, _ := UserFrom(r.Context())
		if err := s.mayImpersonate(r, u, want); err != nil {
			writeStatus(w, err)
			return
		}
		r = r.Clone(WithUser(r.Context(), want))
		for k := range r.Header {
			if strings.HasPrefix(k, "Impersonate-") {
				r.Header.Del(k)
			}
		}
		h.ServeHTTP(w, r)
	})
}

// impersonated is the user r's headers ask for, and whether they ask.
func impersonated(r *http.Request) (User, bool, error) {
	u := User{Name: r.Header.Get(impersonateUser), UID: r.Header.Get(impersonateUID), Groups: r.Header.Values(impersonateGroup)}
	for k, v := range r.Header {
		if key, ok := strings.CutPrefix(k, textproto.CanonicalMIMEHeaderKey(impersonateExtraPrefix)); ok {
			if u.Extra == nil {
				u.Extra = map[string][]string{}
			}
			u.Extra[strings.ToLower(key)] = v
		}
	}
	if u.Name == "" && u.UID == "" && len(u.Groups) == 0 && u.Extra == nil {
		return User{}, false, nil
	}
	if u.Name == "" {
		return User{}, true, apierrors.NewBadRequest("impersonating groups, a uid or extras needs a user (Impersonate-User)")
	}
	if ns, _, ok := serviceAccountOf(u.Name); ok {
		u.Groups = append(slices.Clone(u.Groups), "system:serviceaccounts", "system:serviceaccounts:"+ns)
	}
	if u.Name != "system:anonymous" && !slices.Contains(u.Groups, GroupAuthenticated) {
		u.Groups = append(slices.Clone(u.Groups), GroupAuthenticated)
	}
	return u, true, nil
}

// serviceAccountOf splits a service account's user name.
func serviceAccountOf(user string) (ns, name string, ok bool) {
	rest, ok := strings.CutPrefix(user, serviceAccountPrefix)
	if !ok {
		return "", "", false
	}
	ns, name, ok = strings.Cut(rest, ":")
	return ns, name, ok && ns != "" && name != ""
}

func (s *Server) mayImpersonate(r *http.Request, u User, want User) error {
	if s.authorizer == nil {
		return nil
	}
	type ask struct{ group, resource, sub, ns, name string }
	asks := []ask{{"", "users", "", "", want.Name}}
	if ns, name, ok := serviceAccountOf(want.Name); ok {
		asks[0] = ask{"", "serviceaccounts", "", ns, name}
	}
	for _, g := range r.Header.Values(impersonateGroup) {
		asks = append(asks, ask{"", "groups", "", "", g})
	}
	if want.UID != "" {
		asks = append(asks, ask{"authentication.k8s.io", "uids", "", "", want.UID})
	}
	for k, vs := range want.Extra {
		for _, v := range vs {
			asks = append(asks, ask{"authentication.k8s.io", "userextras", k, "", v})
		}
	}
	for _, a := range asks {
		at := Attributes{User: u, Verb: "impersonate", APIGroup: a.group, Resource: a.resource, Subres: a.sub,
			Namespace: a.ns, Name: a.name, ResourceRequest: true}
		if d, _, err := s.authorizer.Authorize(r.Context(), at); err != nil || d != DecisionAllow {
			return apierrors.NewForbidden(schema.GroupResource{Group: a.group, Resource: a.resource}, a.name,
				fmt.Errorf("user %q cannot impersonate %s %q", u.Name, strings.TrimSuffix(a.resource, "s"), a.name))
		}
	}
	return nil
}
