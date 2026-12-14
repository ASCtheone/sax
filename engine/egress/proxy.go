package egress

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultDialTimeout = 10 * time.Second
	readHeaderTimeout  = 30 * time.Second
	readTimeout        = 5 * time.Minute // a whole plain-HTTP request; CONNECT tunnels clear it
	serverIdleTimeout  = 2 * time.Minute
	maxHeaderBytes     = 64 << 10
	// MaxConns caps one proxy's concurrent client connections.
	MaxConns = 256
	// DefaultPort is where the engine serves a sandbox network's proxy,
	// on the network's gateway address.
	DefaultPort = "3128"
)

// DeniedError is a connection the policy refuses.
type DeniedError struct {
	Target, Reason string
}

func (e *DeniedError) Error() string {
	return fmt.Sprintf("egress to %s denied: %s", e.Target, e.Reason)
}

// Proxy is the egress proxy: an http.Handler for forward-proxy requests
// (absolute-form HTTP and CONNECT).
type Proxy struct {
	Policy Policy
	// Clients is who may use the proxy (the sandbox network's subnet);
	// the zero prefix allows every client.
	Clients netip.Prefix
	// Deny lists addresses never dialled, whatever the policy says: the
	// engine host's own addresses.
	Deny []netip.Prefix
	// Lookup resolves host names; nil uses the system resolver.
	Lookup func(ctx context.Context, host string) ([]netip.Addr, error)
	// Logf, if set, gets one line per decision.
	Logf func(format string, args ...any)
	// OnDecision, if set, gets each decision (it must not block).
	OnDecision  func(Decision)
	DialTimeout time.Duration
	// IdleTimeout ends a tunnel with no traffic either way for this long
	// (default 10 minutes).
	IdleTimeout time.Duration
	// UpstreamRoots verify the hosts the proxy adds credentials for; nil
	// uses the system's roots.
	UpstreamRoots *x509.CertPool

	creds  atomic.Pointer[Credentials]
	policy atomic.Pointer[Policy] // SetPolicy's; nil: Policy

	once     sync.Once
	rp       *httputil.ReverseProxy
	upstream *http.Transport

	mu      sync.Mutex
	tunnels map[net.Conn]struct{}
	closed  bool
}

// NewServer serves p with timeouts and size limits; serve it on a
// LimitListener.
func NewServer(p *Proxy) *http.Server {
	return &http.Server{Handler: p, ReadHeaderTimeout: readHeaderTimeout, ReadTimeout: readTimeout,
		IdleTimeout: serverIdleTimeout, MaxHeaderBytes: maxHeaderBytes}
}

// ServeHTTP implements http.Handler.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := p.checkClient(r.RemoteAddr); err != nil {
		p.deny(w, r, err)
		return
	}
	if r.Method == http.MethodConnect {
		p.connect(w, r)
		return
	}
	p.forward(w, r)
}

func (p *Proxy) checkClient(remote string) error {
	if !p.Clients.IsValid() {
		return nil
	}
	ap, err := netip.ParseAddrPort(remote)
	if err != nil || !p.Clients.Contains(ap.Addr().Unmap()) {
		return &DeniedError{Target: "proxy", Reason: "client " + remote + " is not in the sandbox network"}
	}
	return nil
}

// forward proxies one absolute-form plain HTTP request.
func (p *Proxy) forward(w http.ResponseWriter, r *http.Request) {
	if !r.URL.IsAbs() || r.URL.Scheme != "http" || r.URL.Host == "" {
		http.Error(w, "sax egress proxy: only absolute http:// URLs and CONNECT are proxied", http.StatusBadRequest)
		return
	}
	port := r.URL.Port()
	if port == "" {
		port = "80"
	}
	target := net.JoinHostPort(r.URL.Hostname(), port)
	if _, _, err := p.checkHost(target); err != nil {
		p.deny(w, r, err)
		return
	}
	p.decide(Decision{Action: "allow", Method: r.Method, Target: target, Client: r.RemoteAddr})
	p.once.Do(p.init)
	p.rp.ServeHTTP(w, r)
}

func (p *Proxy) init() {
	p.upstream = p.upstreamTransport()
	tr := &http.Transport{
		DialContext:     p.dial,
		MaxIdleConns:    32,
		IdleConnTimeout: 90 * time.Second,
	}
	p.rp = &httputil.ReverseProxy{
		Transport: tr,
		Rewrite: func(pr *httputil.ProxyRequest) {
			// the URL's host is the one checked and dialled: a different
			// Host header would front for a host off the list
			pr.Out.URL, pr.Out.Host = pr.In.URL, ""
		},
		ErrorHandler: p.dialError,
	}
}

// dialError answers a failed dial: 403 for the policy, else 502.
func (p *Proxy) dialError(w http.ResponseWriter, r *http.Request, err error) {
	var d *DeniedError
	if errors.As(err, &d) {
		p.deny(w, r, d)
		return
	}
	p.decide(Decision{Action: "error", Method: r.Method, Target: r.Host, Client: r.RemoteAddr, Reason: err.Error()})
	http.Error(w, "sax egress proxy: "+err.Error(), http.StatusBadGateway)
}

// checkHost applies the policy to host:port by name and returns the
// normalized host and the port.
func (p *Proxy) checkHost(target string) (string, int, error) {
	host, ps, err := net.SplitHostPort(target)
	if err != nil {
		return "", 0, &DeniedError{Target: target, Reason: "not host:port"}
	}
	port, err := strconv.Atoi(ps)
	norm, ok := NormalizeHost(host)
	if err != nil || !ok || !p.CurrentPolicy().AllowsHost(norm, port) {
		return "", 0, &DeniedError{Target: target, Reason: "not on the allow-list"}
	}
	return norm, port, nil
}

// dial connects to an allowed target, choosing among its addresses only
// those the policy allows; the address dialled is the one checked.
func (p *Proxy) dial(ctx context.Context, network, target string) (net.Conn, error) {
	host, port, err := p.checkHost(target)
	if err != nil {
		return nil, err
	}
	addrs, err := p.resolve(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", host, err)
	}
	timeout := p.DialTimeout
	if timeout == 0 {
		timeout = defaultDialTimeout
	}
	d := net.Dialer{Timeout: timeout}
	var lastErr error
	for _, a := range addrs {
		if !p.allowsAddr(a, port) {
			continue
		}
		c, err := d.DialContext(ctx, network, netip.AddrPortFrom(a.Unmap(), uint16(port)).String())
		if err == nil {
			return c, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		return nil, &DeniedError{Target: target, Reason: "it resolves only to private or blocked addresses"}
	}
	return nil, lastErr
}

func (p *Proxy) allowsAddr(a netip.Addr, port int) bool {
	if !p.CurrentPolicy().AllowsIP(a, port) {
		return false
	}
	for _, d := range p.Deny {
		if d.Contains(a.Unmap()) {
			return false
		}
	}
	return true
}

func (p *Proxy) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{a}, nil
	}
	if p.Lookup != nil {
		return p.Lookup(ctx, host)
	}
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

func (p *Proxy) deny(w http.ResponseWriter, r *http.Request, err error) {
	p.decide(denial(r.Method, r.Host, r.RemoteAddr, err))
	w.Header().Set("X-Sax-Egress", "denied")
	http.Error(w, "sax sandbox: "+err.Error(), http.StatusForbidden)
}

func (p *Proxy) logf(format string, args ...any) {
	if p.Logf != nil {
		p.Logf(format, args...)
	}
}
