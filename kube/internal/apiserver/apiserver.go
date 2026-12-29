// Package apiserver is sax k's Kubernetes-compatible API server: core/v1
// Namespaces and ConfigMaps on sax's store, with discovery, list and
// watch, the three patch types and kubectl's tables. kubectl works with it
// for get, create, apply, edit, patch and delete.
package apiserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"runtime"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/asc/sax/kube/internal/store"
)

// KubernetesMajor and KubernetesMinor are the Kubernetes API version sax k
// implements, as /version reports it (kubectl compares it with its own).
const (
	KubernetesMajor = "1"
	KubernetesMinor = "37"
)

// Build says which sax built the server.
type Build struct {
	Version, Commit, Date string
}

// versionInfo is Kubernetes' version.Info, as /version returns it.
type versionInfo struct {
	Major        string `json:"major"`
	Minor        string `json:"minor"`
	GitVersion   string `json:"gitVersion"`
	GitCommit    string `json:"gitCommit"`
	GitTreeState string `json:"gitTreeState"`
	BuildDate    string `json:"buildDate"`
	GoVersion    string `json:"goVersion"`
	Compiler     string `json:"compiler"`
	Platform     string `json:"platform"`
}

// Server serves the API from a store.
type Server struct {
	st       *store.Store
	build    Build
	now      func() time.Time
	byPlural map[string]*resource
	order    []*resource
}

// New is a server on st.
func New(st *store.Store, b Build) *Server {
	s := &Server{st: st, build: b, now: time.Now, byPlural: map[string]*resource{}}
	for _, r := range resources() {
		s.byPlural[r.plural] = r
		s.order = append(s.order, r)
	}
	return s
}

// Handler serves the API, without authentication (see Authenticated).
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, p := range []string{"/healthz", "/livez", "/readyz"} {
		mux.HandleFunc("GET "+p, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte("ok"))
		})
	}
	mux.HandleFunc("GET /version", s.version)
	mux.HandleFunc("GET /api", s.apiVersions)
	mux.HandleFunc("GET /api/v1", s.resourceList)
	mux.HandleFunc("GET /apis", s.groupList)
	mux.HandleFunc("GET /openapi/v3", s.openAPIPaths)
	mux.HandleFunc("GET /openapi/v3/api/v1", s.openAPIv1)
	mux.HandleFunc("/api/v1/", s.serveResource)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeStatus(w, apierrors.NewNotFound(schema.GroupResource{}, ""))
	})
	return mux
}

func (s *Server) version(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, versionInfo{Major: KubernetesMajor, Minor: KubernetesMinor,
		GitVersion: s.gitVersion(), GitCommit: s.build.Commit, GitTreeState: "clean", BuildDate: s.build.Date,
		GoVersion: runtime.Version(), Compiler: runtime.Compiler, Platform: runtime.GOOS + "/" + runtime.GOARCH})
}

func (s *Server) gitVersion() string {
	return fmt.Sprintf("v%s.%s.0-sax.%s", KubernetesMajor, KubernetesMinor, s.build.Version)
}

// target is what a request's path names.
type target struct {
	res      *resource
	ns, name string
}

// route parses /api/v1/... into a target.
func (s *Server) route(path string) (target, error) {
	parts := strings.Split(strings.Trim(strings.TrimPrefix(path, "/api/v1/"), "/"), "/")
	var t target
	plural := ""
	switch {
	case len(parts) == 1:
		plural = parts[0]
	case len(parts) == 2:
		plural, t.name = parts[0], parts[1]
	case len(parts) == 3 && parts[0] == "namespaces":
		t.ns, plural = parts[1], parts[2]
	case len(parts) == 4 && parts[0] == "namespaces":
		t.ns, plural, t.name = parts[1], parts[2], parts[3]
	}
	t.res = s.byPlural[plural]
	if t.res == nil || (t.ns != "" && !t.res.namespaced) || (t.name != "" && t.res.namespaced && t.ns == "") {
		return target{}, apierrors.NewNotFound(schema.GroupResource{Resource: plural}, "")
	}
	return t, nil
}

func (s *Server) serveResource(w http.ResponseWriter, r *http.Request) {
	t, err := s.route(r.URL.Path)
	if err != nil {
		writeStatus(w, err)
		return
	}
	q := r.URL.Query()
	switch {
	case t.name == "" && r.Method == http.MethodGet && isTrue(q.Get("watch")):
		s.watch(w, r, t)
	case t.name == "" && r.Method == http.MethodGet:
		s.list(w, r, t)
	case t.name == "" && r.Method == http.MethodPost && (t.ns != "" || !t.res.namespaced):
		s.create(w, r, t)
	case t.name != "" && r.Method == http.MethodGet:
		s.get(w, r, t)
	case t.name != "" && r.Method == http.MethodPut:
		s.replace(w, r, t)
	case t.name != "" && r.Method == http.MethodPatch:
		s.patch(w, r, t)
	case t.name != "" && r.Method == http.MethodDelete:
		s.delete(w, r, t)
	default:
		writeStatus(w, apierrors.NewMethodNotSupported(t.res.groupResource(), strings.ToLower(r.Method)))
	}
}

func isTrue(s string) bool { return s == "true" || s == "1" }

// Authenticated lets only clients with a verified certificate past, but
// for the health checks and /version.
func Authenticated(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz", "/livez", "/readyz", "/version":
		default:
			if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
				writeStatus(w, apierrors.NewUnauthorized("a client certificate is required"))
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}

// Serve serves srv on l until ctx ends, then shuts down. With srv's
// TLSConfig set, it serves TLS.
func Serve(ctx context.Context, l net.Listener, srv *http.Server) error {
	if srv.ReadHeaderTimeout == 0 {
		srv.ReadHeaderTimeout = 10 * time.Second
	}
	done := make(chan error, 1)
	go func() {
		if srv.TLSConfig != nil {
			done <- srv.ServeTLS(l, "", "")
		} else {
			done <- srv.Serve(l)
		}
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	// watches are long requests: past the timeout, cut them off
	if err := srv.Shutdown(sctx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("shut down: %w", err)
	}
	srv.Close()
	if err := <-done; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

const shutdownTimeout = 5 * time.Second

// Compact compacts the store every interval, to the revision it was at
// the tick before, so a watch has an interval to catch up.
func (s *Server) Compact(ctx context.Context, interval time.Duration, logf func(string, ...any)) {
	t := time.NewTicker(interval)
	defer t.Stop()
	var prev int64
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if prev > 0 {
			if err := s.st.Compact(prev); err != nil {
				logf("compact the store: %v", err)
			}
		}
		rev, err := s.st.Revision()
		if err != nil {
			logf("compact the store: %v", err)
			continue
		}
		prev = rev
	}
}
