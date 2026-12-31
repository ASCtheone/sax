package apiserver

import (
	"fmt"
	"net/http"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// authorizePaths asks the authorizer about non-resource requests
// (discovery, OpenAPI, the backup), as Kubernetes does, so that the
// system:discovery role applies. Resource requests are asked once
// routed (serveResource); the health checks and /version stay open to
// all, as they are before authentication, so failover's probes never
// depend on a binding.
func (s *Server) authorizePaths(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.authorizer == nil || anonymousPath(r.URL.Path) || resourcePath(r.URL.Path) {
			h.ServeHTTP(w, r)
			return
		}
		u, _ := UserFrom(r.Context())
		a := Attributes{User: u, Verb: strings.ToLower(r.Method), Path: r.URL.Path}
		d, reason, err := s.authorizer.Authorize(r.Context(), a)
		if d != DecisionAllow {
			if err != nil {
				reason = err.Error()
			}
			writeStatus(w, forbiddenPath(a, reason))
			return
		}
		h.ServeHTTP(w, r)
	})
}

// resourcePath is whether p names resources: under /api/v1/ or
// /apis/GROUP/VERSION/, and not the group version itself.
func resourcePath(p string) bool {
	if rest, ok := strings.CutPrefix(p, "/api/v1/"); ok {
		return rest != ""
	}
	rest, ok := strings.CutPrefix(p, "/apis/")
	parts := strings.SplitN(rest, "/", 3)
	return ok && len(parts) == 3 && parts[2] != ""
}

// forbiddenPath is Kubernetes' refusal of a non-resource request.
func forbiddenPath(a Attributes, reason string) error {
	msg := fmt.Sprintf("User %q cannot %s path %q", a.User.Name, a.Verb, a.Path)
	if reason != "" {
		msg += ": " + reason
	}
	return apierrors.NewForbidden(schema.GroupResource{}, "", fmt.Errorf("%s", msg))
}
