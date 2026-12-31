package apiserver

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/validation/path"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// User is who a request is from, as Kubernetes' user.Info: from a client
// certificate, its common name and organizations; from an Authenticator,
// what that says.
type User struct {
	Name   string
	UID    string
	Groups []string
	Extra  map[string][]string
}

// Kubernetes' groups every authenticated user is in, and the superusers'.
const (
	GroupAuthenticated = "system:authenticated"
	GroupMasters       = adminGroup
)

// InternalUser is the server's own connection to itself (the
// controllers'), a superuser as Kubernetes' loopback client is.
var InternalUser = User{Name: "system:sax-k-internal", Groups: []string{GroupMasters, GroupAuthenticated}}

// Authenticator finds who a request is from by what it carries besides a
// client certificate (a bearer token): ok is false when it carries
// nothing the authenticator knows, err set when what it carries is wrong.
type Authenticator interface {
	Authenticate(r *http.Request) (u User, ok bool, err error)
}

type userKey struct{}

// WithUser is ctx with the request's user.
func WithUser(ctx context.Context, u User) context.Context {
	return context.WithValue(ctx, userKey{}, u)
}

// UserFrom is the user WithUser put in ctx.
func UserFrom(ctx context.Context) (User, bool) {
	u, ok := ctx.Value(userKey{}).(User)
	return u, ok
}

// AsUser serves h with every request from u: the server's connection to
// itself, which has no certificate.
func AsUser(h http.Handler, u User) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(WithUser(r.Context(), u)))
	})
}

// certUser is the user of r's verified client certificate.
func certUser(r *http.Request) (User, bool) {
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.VerifiedChains[0]) == 0 {
		return User{}, false
	}
	sub := r.TLS.VerifiedChains[0][0].Subject
	groups := slices.Clone(sub.Organization)
	if !slices.Contains(groups, GroupAuthenticated) {
		groups = append(groups, GroupAuthenticated)
	}
	return User{Name: sub.CommonName, Groups: groups}, true
}

// AddAuthenticator makes the server accept what a also knows (before it
// serves).
func (s *Server) AddAuthenticator(a Authenticator) {
	s.authenticators = append(slices.Clone(s.authenticators), a)
}

// Authenticated lets only requests from a known user past (a verified
// client certificate, else what an Authenticator knows), but for the
// health checks and /version, and puts the user in their context.
func (s *Server) Authenticated(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, ok, err := s.authenticate(r)
		switch {
		case err != nil:
			writeStatus(w, apierrors.NewUnauthorized(err.Error()))
			return
		case ok:
			r = r.WithContext(WithUser(r.Context(), u))
		case !anonymousPath(r.URL.Path):
			writeStatus(w, apierrors.NewUnauthorized("a client certificate is required"))
			return
		}
		h.ServeHTTP(w, r)
	})
}

func anonymousPath(p string) bool {
	switch p {
	case "/healthz", "/livez", "/readyz", "/version":
		return true
	}
	return false
}

func (s *Server) authenticate(r *http.Request) (User, bool, error) {
	if u, ok := certUser(r); ok {
		return u, true, nil
	}
	for _, a := range s.authenticators {
		u, ok, err := a.Authenticate(r)
		if err != nil {
			return User{}, false, err
		}
		if ok {
			if !slices.Contains(u.Groups, GroupAuthenticated) {
				u.Groups = append(slices.Clone(u.Groups), GroupAuthenticated)
			}
			return u, true, nil
		}
	}
	return User{}, false, nil
}

// Decision is an Authorizer's answer.
type Decision int

const (
	// DecisionNoOpinion leaves the request to the next authorizer; with
	// none left, it is refused.
	DecisionNoOpinion Decision = iota
	DecisionAllow
	DecisionDeny
)

// Attributes are what a request does, for authorization, as
// Kubernetes' authorizer.Attributes: a resource request's, or a
// non-resource request's verb (the method, in lower case) and Path.
type Attributes struct {
	User                                   User
	Verb                                   string // get list watch create update patch delete
	APIGroup, APIVersion, Resource, Subres string
	Namespace, Name                        string
	ResourceRequest                        bool
	Path                                   string
}

// Authorizer decides whether a user may do what a request does.
type Authorizer interface {
	Authorize(ctx context.Context, a Attributes) (d Decision, reason string, err error)
}

// SetAuthorizer makes the server ask a about every resource request
// (before it serves); without one, every authenticated user may do
// anything.
func (s *Server) SetAuthorizer(a Authorizer) { s.authorizer = a }

// requestVerb is Kubernetes' verb for r on t.
func requestVerb(r *http.Request, t target) string {
	switch r.Method {
	case http.MethodPost:
		return "create"
	case http.MethodPut:
		return "update"
	case http.MethodPatch:
		return "patch"
	case http.MethodDelete:
		if t.name == "" {
			return "deletecollection"
		}
		return "delete"
	}
	switch {
	case t.name != "" || t.sub != "":
		return "get"
	case isTrue(r.URL.Query().Get("watch")):
		return "watch"
	}
	return "list"
}

// authorize is nil when the request's user may do what r does on t.
func (s *Server) authorize(r *http.Request, t target) error {
	if s.authorizer == nil {
		return nil
	}
	u, _ := UserFrom(r.Context())
	gv := t.res.gvk.GroupVersion()
	a := Attributes{User: u, Verb: requestVerb(r, t), APIGroup: gv.Group, APIVersion: gv.Version,
		Resource: t.res.plural, Subres: t.sub, Namespace: t.ns, Name: t.name, ResourceRequest: true}
	if a.Name == "" && (a.Verb == "list" || a.Verb == "watch") {
		a.Name = selectedName(r) // as Kubernetes: one object's list or watch is by its name
	}
	d, reason, err := s.authorizer.Authorize(r.Context(), a)
	if d == DecisionAllow {
		return nil
	}
	if err != nil {
		reason = err.Error()
	}
	return forbidden(a, reason)
}

// selectedName is the name a list or watch selects with a
// metadata.name field selector: as in Kubernetes, a rule with
// resourceNames lets it through (an informer on one Secret, as
// cert-manager's webhook runs).
func selectedName(r *http.Request) string {
	sel, err := fields.ParseSelector(r.URL.Query().Get("fieldSelector"))
	if err != nil {
		return ""
	}
	name, ok := sel.RequiresExactMatch("metadata.name")
	if !ok || len(path.IsValidPathSegmentName(name)) > 0 {
		return ""
	}
	return name
}

// forbidden is Kubernetes' refusal of a, with the authorizer's reason.
func forbidden(a Attributes, reason string) error {
	res := a.Resource
	if a.Subres != "" {
		res += "/" + a.Subres
	}
	msg := fmt.Sprintf("User %q cannot %s resource %q in API group %q", a.User.Name, a.Verb, res, a.APIGroup)
	if a.Namespace != "" {
		msg += fmt.Sprintf(" in the namespace %q", a.Namespace)
	}
	if a.Name == "" && a.Namespace == "" {
		msg += " at the cluster scope"
	}
	if reason != "" {
		msg += ": " + reason
	}
	return apierrors.NewForbidden(schema.GroupResource{Group: a.APIGroup, Resource: res}, a.Name, fmt.Errorf("%s", msg))
}
