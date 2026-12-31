// Package apiserver is sax k's Kubernetes-compatible API server, on sax's
// store: core/v1 Namespaces, ConfigMaps and Pods, apps/v1 Deployments and
// ReplicaSets, with their status and scale subresources, discovery, list
// and watch, the three patch types and kubectl's tables.
package apiserver

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"runtime"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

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
	st    store.KV
	build Build
	now   func() time.Time
	// isLeader is whether this server leads, on a replicated store
	isLeader func() bool
	ready    func() error // /readyz's check
	// byGV, order and groupVersions are the built-in kinds: set by New,
	// never changed after (CRDs' kinds are in custom, which may)
	byGV  map[schema.GroupVersion]map[string]*resource
	order []*resource
	// groupVersions is the API groups' versions after core/v1, in order.
	groupVersions []schema.GroupVersion
	custom        *customKinds
	namespaces    *resource
	nodeTLS       *tls.Config
	serviceCIDR   netip.Prefix // the cluster IPs'
	// tolerationSeconds is new pods' toleration of an unready node
	tolerationSeconds int64
	// authenticators, authorizer and admitters are set before serving
	authenticators []Authenticator
	authorizer     Authorizer
	admitters      []Admitter
	metrics        metricsStore // the nodes' and pods' usage, scraped
	// saTokens issues and checks service account tokens, once enabled
	saTokens *ServiceAccountTokens
	openapi  openAPIServices // /openapi/v2 and /openapi/v3
}

// New is a server on st.
func New(st store.KV, b Build) *Server {
	s := &Server{st: st, build: b, now: time.Now, byGV: map[schema.GroupVersion]map[string]*resource{},
		custom: newCustomKinds(), serviceCIDR: netip.MustParsePrefix(DefaultServiceCIDR), tolerationSeconds: DefaultTolerationSeconds}
	for _, r := range resources() {
		gv := r.gvk.GroupVersion()
		if s.byGV[gv] == nil {
			s.byGV[gv] = map[string]*resource{}
			if gv.Group != "" {
				s.groupVersions = append(s.groupVersions, gv)
			}
		}
		s.byGV[gv][r.plural] = r
		s.order = append(s.order, r)
	}
	s.namespaces = s.byGV[corev1.SchemeGroupVersion]["namespaces"]
	return s
}

// Handler serves the API, without authentication (see Authenticated).
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, p := range []string{"/healthz", "/livez", "/readyz"} {
		mux.HandleFunc("GET "+p, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			if p == "/readyz" && s.ready != nil {
				if err := s.ready(); err != nil {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = fmt.Fprintf(w, "not ready: %v", err)
					return
				}
			}
			_, _ = w.Write([]byte("ok"))
		})
	}
	mux.HandleFunc("GET /version", s.version)
	mux.HandleFunc("GET /api", s.apiVersions)
	mux.HandleFunc("GET /api/{$}", s.apiVersions) // kubectl proxy asks for /api/
	mux.HandleFunc("GET /api/v1", s.resourceList)
	mux.HandleFunc("GET /apis", s.groupList)
	mux.HandleFunc("GET /apis/{$}", s.groupList)
	mux.HandleFunc("GET /apis/{group}", s.group)
	mux.HandleFunc("GET /apis/{group}/{$}", s.group)
	mux.HandleFunc("GET /apis/{group}/{version}", s.resourceList)
	mux.HandleFunc("GET /openapi/v2", s.openAPIV2)
	mux.HandleFunc("GET /openapi/v3", s.openAPIPaths)
	mux.HandleFunc("GET /openapi/v3/api/v1", s.openAPI)
	mux.HandleFunc("GET /openapi/v3/apis/{group}/{version}", s.openAPI)
	mux.HandleFunc("GET "+OIDCConfigPath, s.serveOIDCConfig)
	mux.HandleFunc("GET "+JWKSPath, s.serveJWKS)
	mux.HandleFunc("GET "+BackupPath, s.backup)
	mux.HandleFunc("GET "+VolumesPath+"/{pv}/{op}", s.volumeOp("export"))
	mux.HandleFunc("PUT "+VolumesPath+"/{pv}/{op}", s.volumeOp("import"))
	mux.HandleFunc("/api/v1/", s.serveResource)
	mux.HandleFunc("/apis/", s.serveResource)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeStatus(w, apierrors.NewNotFound(schema.GroupResource{}, ""))
	})
	return s.impersonation(s.authorizePaths(mux))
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
	sub      string // a subresource: status, scale
}

// route parses /api/v1/... and /apis/GROUP/VERSION/... into a target.
func (s *Server) route(path string) (target, error) {
	var gv schema.GroupVersion
	var rest string
	if r, ok := strings.CutPrefix(path, "/api/v1/"); ok {
		gv, rest = corev1.SchemeGroupVersion, r
	} else if parts := strings.SplitN(strings.TrimPrefix(path, "/apis/"), "/", 3); len(parts) == 3 {
		gv, rest = schema.GroupVersion{Group: parts[0], Version: parts[1]}, parts[2]
	}
	byPlural := func(plural string) *resource {
		if plural == "" {
			return nil
		}
		return s.lookup(gv, plural)
	}
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	var t target
	plural := ""
	switch n := len(parts); {
	// NAME/proxy/PATH...: the proxy's path is the request's (proxy.go)
	case n >= 3 && (n <= 5 || parts[4] == "proxy") && parts[0] == "namespaces" && byPlural(parts[2]) != nil && byPlural(parts[2]).namespaced:
		t.ns, plural = parts[1], parts[2]
		if n >= 4 {
			t.name = parts[3]
		}
		if n >= 5 {
			t.sub = parts[4]
		}
	case n <= 3 || parts[2] == "proxy":
		plural = parts[0]
		if n >= 2 {
			t.name = parts[1]
		}
		if n >= 3 {
			t.sub = parts[2]
		}
	}
	t.res = byPlural(plural)
	if t.res == nil || plural == "" || (t.ns != "" && !t.res.namespaced) || (t.name != "" && t.res.namespaced && t.ns == "") ||
		(t.sub != "" && !slices.Contains(t.res.subresources(), t.sub)) {
		return target{}, apierrors.NewNotFound(schema.GroupResource{Group: gv.Group, Resource: plural}, "")
	}
	return t, nil
}

func (s *Server) serveResource(w http.ResponseWriter, r *http.Request) {
	t, err := s.route(r.URL.Path)
	if err != nil {
		writeStatus(w, err)
		return
	}
	if err := s.authorize(r, t); err != nil {
		writeStatus(w, err)
		return
	}
	r = r.WithContext(withWarnings(r.Context(), w))
	if t.res.serve != nil {
		t.res.serve(s, w, r, t)
		return
	}
	if h := t.res.handlers[t.sub]; h != nil {
		if t.sub == "" && (wantsTable(r) || wantsMetadata(r)) {
			// a kind that is never stored (a review) has no table or
			// metadata, as in Kubernetes
			writeStatus(w, notAcceptable(r))
			return
		}
		h(s, w, r, t)
		return
	}
	q := r.URL.Query()
	switch {
	case t.sub == "scale":
		s.serveScale(w, r, t)
	case t.sub == "binding" && r.Method == http.MethodPost:
		s.bind(w, r, t)
	case t.sub == "eviction" && r.Method == http.MethodPost:
		s.evict(w, r, t)
	case t.sub == "binding" || t.sub == "eviction":
		writeStatus(w, apierrors.NewMethodNotSupported(t.res.groupResource(), strings.ToLower(r.Method)))
	case t.sub == "log":
		s.podLog(w, r, t)
	case t.sub == "exec":
		s.podExec(w, r, t)
	case t.sub == "attach":
		s.podAttach(w, r, t)
	case t.sub == "portforward":
		s.podPortForward(w, r, t)
	case t.sub != "" && r.Method == http.MethodGet:
		s.get(w, r, t)
	case t.sub != "" && r.Method != http.MethodPut && r.Method != http.MethodPatch:
		writeStatus(w, apierrors.NewMethodNotSupported(t.res.groupResource(), strings.ToLower(r.Method)))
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
	case t.name == "" && t.sub == "" && r.Method == http.MethodDelete:
		s.deleteCollection(w, r, t)
	default:
		writeStatus(w, apierrors.NewMethodNotSupported(t.res.groupResource(), strings.ToLower(r.Method)))
	}
}

func isTrue(s string) bool { return s == "true" || s == "1" }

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
// SetLeader tells a server on a replicated store whether it leads, for
// what one server does for all (compaction).
func (s *Server) SetLeader(isLeader func() bool) { s.isLeader = isLeader }

// SetReadyCheck makes /readyz answer 503 while check fails: a server on a
// replicated store that lost its quorum, so that clients go to another.
func (s *Server) SetReadyCheck(check func() error) { s.ready = check }

func (s *Server) follower() bool { return s.isLeader != nil && !s.isLeader() }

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
		if s.follower() { // the leader compacts, for every server
			prev = 0
			continue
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

// notAcceptable is 406: the client asked for a form the kind hasn't.
func notAcceptable(r *http.Request) error {
	return apierrors.NewGenericServerResponse(http.StatusNotAcceptable, r.Method, schema.GroupResource{}, "",
		"only the following media types are accepted: application/json, application/yaml, application/vnd.kubernetes.protobuf", 0, false)
}
