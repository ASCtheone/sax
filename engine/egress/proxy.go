package egress

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"strconv"
	"sync"
	"time"
)

const (
	defaultDialTimeout = 10 * time.Second
	readHeaderTimeout  = 30 * time.Second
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
	// Lookup resolves host names; nil uses the system resolver.
	Lookup func(ctx context.Context, host string) ([]netip.Addr, error)
	// Logf, if set, gets one line per decision.
	Logf        func(format string, args ...any)
	DialTimeout time.Duration

	once sync.Once
	rp   *httputil.ReverseProxy
}

// NewServer serves p with sane timeouts.
func NewServer(p *Proxy) *http.Server {
	return &http.Server{Handler: p, ReadHeaderTimeout: readHeaderTimeout}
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
	host, port := r.URL.Hostname(), r.URL.Port()
	if port == "" {
		port = "80"
	}
	if err := p.checkHost(net.JoinHostPort(host, port)); err != nil {
		p.deny(w, r, err)
		return
	}
	p.logf("egress allow %s %s from %s", r.Method, net.JoinHostPort(host, port), r.RemoteAddr)
	p.once.Do(p.init)
	p.rp.ServeHTTP(w, r)
}

func (p *Proxy) init() {
	tr := &http.Transport{
		DialContext:           p.dial,
		MaxIdleConns:          32,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: 0, // long polls and streams are fine
	}
	p.rp = &httputil.ReverseProxy{
		Transport: tr,
		Rewrite: func(pr *httputil.ProxyRequest) {
			// the URL's host is the one checked and dialled: a different
			// Host header would front for a host off the list
			pr.Out.URL, pr.Out.Host = pr.In.URL, ""
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			var d *DeniedError
			if errors.As(err, &d) {
				p.deny(w, r, d)
				return
			}
			p.logf("egress error %s %s: %v", r.Method, r.URL.Host, err)
			http.Error(w, "sax egress proxy: "+err.Error(), http.StatusBadGateway)
		},
	}
}

// connect tunnels a CONNECT request.
func (p *Proxy) connect(w http.ResponseWriter, r *http.Request) {
	target := r.Host
	up, err := p.dial(r.Context(), "tcp", target)
	if err != nil {
		var d *DeniedError
		if errors.As(err, &d) {
			p.deny(w, r, d)
			return
		}
		p.logf("egress error CONNECT %s: %v", target, err)
		http.Error(w, "sax egress proxy: "+err.Error(), http.StatusBadGateway)
		return
	}
	p.logf("egress allow CONNECT %s from %s", target, r.RemoteAddr)
	hj, ok := w.(http.Hijacker)
	if !ok {
		up.Close()
		http.Error(w, "sax egress proxy: cannot tunnel", http.StatusInternalServerError)
		return
	}
	down, buf, err := hj.Hijack()
	if err != nil {
		up.Close()
		return
	}
	if _, err := io.WriteString(down, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		down.Close()
		up.Close()
		return
	}
	if n := buf.Reader.Buffered(); n > 0 { // bytes the client sent early
		b, _ := buf.Reader.Peek(n)
		if _, err := up.Write(b); err != nil {
			down.Close()
			up.Close()
			return
		}
	}
	splice(down, up)
}

// splice copies both ways until both sides are done, passing half-closes.
func splice(a, b net.Conn) {
	var wg sync.WaitGroup
	cp := func(dst, src net.Conn) {
		defer wg.Done()
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		} else {
			_ = dst.Close()
		}
	}
	wg.Add(2)
	go cp(a, b)
	go cp(b, a)
	wg.Wait()
	a.Close()
	b.Close()
}

// checkHost applies the policy to host:port by name.
func (p *Proxy) checkHost(target string) error {
	host, ps, err := net.SplitHostPort(target)
	if err != nil {
		return &DeniedError{Target: target, Reason: "not host:port"}
	}
	port, err := strconv.Atoi(ps)
	if err != nil || !p.Policy.AllowsHost(host, port) {
		return &DeniedError{Target: target, Reason: "not on the allow-list"}
	}
	return nil
}

// dial connects to an allowed target, choosing among its addresses only
// those the policy allows; the address dialled is the one checked.
func (p *Proxy) dial(ctx context.Context, network, target string) (net.Conn, error) {
	if err := p.checkHost(target); err != nil {
		return nil, err
	}
	host, port, _ := net.SplitHostPort(target)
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
		if !p.Policy.AllowsIP(a) {
			continue
		}
		c, err := d.DialContext(ctx, network, net.JoinHostPort(a.Unmap().String(), port))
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
	p.logf("egress deny %s %s from %s: %v", r.Method, r.Host, r.RemoteAddr, err)
	w.Header().Set("X-Sax-Egress", "denied")
	http.Error(w, "sax sandbox: "+err.Error(), http.StatusForbidden)
}

func (p *Proxy) logf(format string, args ...any) {
	if p.Logf != nil {
		p.Logf(format, args...)
	}
}
