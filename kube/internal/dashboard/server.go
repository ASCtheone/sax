// Package dashboard is sax k dashboard: a small web UI for a cluster. It
// acts with the credentials of the kubeconfig it was started with (often
// the admin's), so every request needs the run's random token.
package dashboard

import (
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	metricsclient "k8s.io/metrics/pkg/client/clientset/versioned"
)

//go:embed static
var staticFiles embed.FS

const (
	// CookieName holds the token once the browser has opened the URL.
	CookieName = "sax_k_dashboard"
	// TokenParam is the URL's query parameter with the token.
	TokenParam = "token"
	// ActionHeader must be on every change: a page elsewhere cannot set it
	// without a CORS preflight, which this server never answers.
	ActionHeader = "X-Sax-Dashboard"

	minTokenLen   = 32
	maxBodyBytes  = 64 << 10
	defaultFlush  = 500 * time.Millisecond
	defaultPend   = 5 * time.Minute
	cookieMaxAge  = 12 * 60 * 60
	contentPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; " +
		"connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
)

// Clients are the cluster's APIs, used as the kubeconfig allows.
type Clients struct {
	Kube    kubernetes.Interface
	Dynamic dynamic.Interface
	// Metrics is metrics.k8s.io; nil shows no CPU and memory.
	Metrics metricsclient.Interface
}

// Options tune a server; the zero values are the defaults.
type Options struct {
	Token string
	// Now is the clock, for problems and restarts (time.Now).
	Now func() time.Time
	// PendingAfter is how long a pod may be Pending before it is a problem.
	PendingAfter time.Duration
	// Flush is how often watch events are pushed to browsers, coalesced.
	Flush time.Duration
}

// Server serves the dashboard.
type Server struct {
	c       Clients
	token   string
	now     func() time.Time
	pending time.Duration
	hub     *hub
	mux     *http.ServeMux
}

// NewToken is a random token for one run.
func NewToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("a random token: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// New is a server for c, which needs Kube and Dynamic.
func New(c Clients, o Options) (*Server, error) {
	if c.Kube == nil || c.Dynamic == nil {
		return nil, errors.New("dashboard: no cluster clients")
	}
	if len(o.Token) < minTokenLen {
		return nil, fmt.Errorf("dashboard: the token must have at least %d characters", minTokenLen)
	}
	s := &Server{c: c, token: o.Token, now: o.Now, pending: o.PendingAfter}
	if s.now == nil {
		s.now = time.Now
	}
	if s.pending <= 0 {
		s.pending = defaultPend
	}
	flush := o.Flush
	if flush <= 0 {
		flush = defaultFlush
	}
	s.hub = newHub(flush)
	s.routes()
	return s, nil
}

// Handler is the server's HTTP handler, with its security headers.
func (s *Server) Handler() http.Handler { return s }

func (s *Server) routes() {
	m := http.NewServeMux()
	static, _ := fs.Sub(staticFiles, "static")
	files := http.FileServerFS(static)
	m.HandleFunc("GET /{$}", s.index)
	m.Handle("GET /static/", s.authed(http.StripPrefix("/static/", files)))
	get := map[string]http.HandlerFunc{
		"/api/overview":   s.overview,
		"/api/workloads":  s.workloads,
		"/api/pods":       s.pods,
		"/api/services":   s.services,
		"/api/ingresses":  s.ingresses,
		"/api/claims":     s.claims,
		"/api/events":     s.events,
		"/api/crds":       s.crds,
		"/api/custom":     s.custom,
		"/api/object":     s.object,
		"/api/logs":       s.logs,
		"/api/watch":      s.watch,
		"/api/namespaces": s.namespaces,
	}
	for p, h := range get {
		m.Handle("GET "+p, s.authed(h))
	}
	for p, h := range map[string]http.HandlerFunc{
		"/api/scale":   s.scale,
		"/api/restart": s.restart,
		"/api/delete":  s.deleteObject,
	} {
		m.Handle("POST "+p, s.authed(s.action(h)))
	}
	s.mux = m
}

// ServeHTTP adds the headers every response gets.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", contentPolicy)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer") // the first URL has the token
	h.Set("Cache-Control", "no-store")
	s.mux.ServeHTTP(w, r)
}

func (s *Server) match(t string) bool {
	return subtle.ConstantTimeCompare([]byte(t), []byte(s.token)) == 1
}

// allowed is whether r carries the token: the cookie, or a bearer header
// for scripts (curl).
func (s *Server) allowed(r *http.Request) bool {
	if c, err := r.Cookie(CookieName); err == nil && s.match(c.Value) {
		return true
	}
	if t, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok && s.match(t) {
		return true
	}
	return false
}

func (s *Server) authed(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.allowed(r) {
			writeJSON(w, http.StatusUnauthorized, apiError{Error: "open the URL sax k dashboard printed: it has this run's token"})
			return
		}
		h.ServeHTTP(w, r)
	})
}

// action guards a change against other origins: the custom header (a
// cross-origin page cannot send it without a preflight) and, when the
// browser sends one, an Origin of this host.
func (s *Server) action(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(ActionHeader) != "1" {
			writeJSON(w, http.StatusForbidden, apiError{Error: "missing " + ActionHeader + " header"})
			return
		}
		if o := r.Header.Get("Origin"); o != "" && o != "http://"+r.Host && o != "https://"+r.Host {
			writeJSON(w, http.StatusForbidden, apiError{Error: "cross-origin request refused"})
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
		h(w, r)
	}
}

// index trades the URL's token for a cookie, then serves the page.
func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	if t := r.URL.Query().Get(TokenParam); t != "" {
		if !s.match(t) {
			http.Error(w, "wrong token: open the URL sax k dashboard printed", http.StatusUnauthorized)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: CookieName, Value: s.token, Path: "/", HttpOnly: true,
			SameSite: http.SameSiteStrictMode, MaxAge: cookieMaxAge})
		http.Redirect(w, r, "/", http.StatusSeeOther) // the token leaves the address bar
		return
	}
	if !s.allowed(r) {
		http.Error(w, "open the URL sax k dashboard printed: it has this run's token", http.StatusUnauthorized)
		return
	}
	b, err := staticFiles.ReadFile("static/index.html")
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(b)
}

type apiError struct {
	Error  string `json:"error"`
	Reason string `json:"reason,omitempty"`
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// writeErr passes the API's refusal on as it is: its code and message.
func writeErr(w http.ResponseWriter, err error) {
	code, body := http.StatusInternalServerError, apiError{Error: err.Error()}
	var st apierrors.APIStatus
	if errors.As(err, &st) {
		if c := st.Status().Code; c >= 400 && c < 600 {
			code = int(c)
		}
		body.Reason = string(st.Status().Reason)
	}
	var bad badRequest
	if errors.As(err, &bad) {
		code = http.StatusBadRequest
	}
	writeJSON(w, code, body)
}

type badRequest struct{ error }

func badf(format string, a ...any) error { return badRequest{fmt.Errorf(format, a...)} }

// decode reads a change's JSON body.
func decode(r *http.Request, v any) error {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		if errors.Is(err, io.EOF) {
			return badf("empty body")
		}
		return badf("bad body: %v", err)
	}
	return nil
}
