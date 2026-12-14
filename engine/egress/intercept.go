package egress

import (
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"strconv"
	"sync"
	"time"
)

const handshakeTimeout = 30 * time.Second

// SetCredentials makes the proxy end TLS for the hosts in c and add their
// credentials upstream; nil goes back to tunnelling every host.
func (p *Proxy) SetCredentials(c *Credentials) { p.creds.Store(c) }

// intercept answers a CONNECT to host:port, which has credential cred:
// the sandbox's TLS ends here, with a certificate from the sandbox CA, and
// each request goes on over a new, verified TLS connection to the same
// host, with the credential set.
func (p *Proxy) intercept(w http.ResponseWriter, r *http.Request, c *Credentials, host string, port int, cred Credential) {
	leaf, err := c.leaf(host)
	if err != nil {
		p.decide(Decision{Action: "error", Method: http.MethodConnect, Target: r.Host, Client: r.RemoteAddr, Reason: err.Error()})
		http.Error(w, "sax egress proxy: "+err.Error(), http.StatusInternalServerError)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "sax egress proxy: cannot tunnel", http.StatusInternalServerError)
		return
	}
	down, buf, err := hj.Hijack()
	if err != nil {
		return
	}
	_ = down.SetDeadline(time.Time{})
	if _, err := io.WriteString(down, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		down.Close()
		return
	}
	raw := net.Conn(down)
	if n := buf.Reader.Buffered(); n > 0 { // a ClientHello sent early
		b, _ := buf.Reader.Peek(n)
		raw = &prefixConn{Conn: down, prefix: append([]byte(nil), b...)}
	}
	tc := tls.Server(raw, &tls.Config{
		Certificates: []tls.Certificate{*leaf},
		NextProtos:   []string{"http/1.1"},
		MinVersion:   tls.VersionTLS12,
	})
	if !p.track(down, tc) {
		return
	}
	defer p.untrack(down, tc)
	_ = tc.SetDeadline(time.Now().Add(handshakeTimeout))
	if err := tc.Handshake(); err != nil {
		p.decide(Decision{Action: "deny", Method: http.MethodConnect, Target: r.Host, Client: r.RemoteAddr,
			Reason: "TLS with the sandbox failed: " + err.Error()})
		tc.Close()
		return
	}
	_ = tc.SetDeadline(time.Time{})
	target := net.JoinHostPort(host, strconv.Itoa(port))
	p.serveIntercepted(tc, r.RemoteAddr, target, host, port, cred)
}

// serveIntercepted serves the sandbox's requests on its TLS connection
// until it closes or idles out.
func (p *Proxy) serveIntercepted(tc *tls.Conn, remote, target, host string, port int, cred Credential) {
	p.once.Do(p.init)
	authority := target
	if port == 443 {
		authority = host
	}
	rp := &httputil.ReverseProxy{
		Transport: p.upstream,
		Rewrite: func(pr *httputil.ProxyRequest) {
			// to the host the CONNECT named, whatever the request says
			pr.Out.URL.Scheme, pr.Out.URL.Host, pr.Out.Host = "https", authority, ""
			pr.Out.Header.Del("Proxy-Authorization")
			pr.Out.Header.Set(cred.Header, cred.Value)
		},
		ErrorHandler: p.dialError,
	}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.decide(Decision{Action: "credential", Method: r.Method, Target: target, Client: remote})
		rp.ServeHTTP(w, r)
	})
	// as for plain HTTP: a whole request within readTimeout, so a sandbox
	// can't hold a connection by trickling a body
	srv := &http.Server{Handler: h, ReadHeaderTimeout: readHeaderTimeout, ReadTimeout: readTimeout,
		IdleTimeout: p.idleTimeout(), MaxHeaderBytes: maxHeaderBytes}
	_ = srv.Serve(newOneConnListener(tc))
}

// upstreamTransport is how intercepted requests leave: dialled through
// the policy, over TLS verified against UpstreamRoots (nil: the system's).
func (p *Proxy) upstreamTransport() *http.Transport {
	return &http.Transport{
		DialContext:         p.dial,
		TLSClientConfig:     &tls.Config{RootCAs: p.UpstreamRoots, MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout: handshakeTimeout,
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        32,
		IdleConnTimeout:     90 * time.Second,
	}
}

// prefixConn replays bytes read before the hijack.
type prefixConn struct {
	net.Conn
	prefix []byte
}

func (c *prefixConn) Read(b []byte) (int, error) {
	if len(c.prefix) > 0 {
		n := copy(b, c.prefix)
		c.prefix = c.prefix[n:]
		return n, nil
	}
	return c.Conn.Read(b)
}

// oneConnListener hands http.Server one connection, then waits for it to
// close, so Serve returns when the connection is done.
type oneConnListener struct {
	conn net.Conn
	once sync.Once
	done chan struct{}
	addr net.Addr
}

func newOneConnListener(c net.Conn) *oneConnListener {
	l := &oneConnListener{done: make(chan struct{}), addr: c.LocalAddr()}
	l.conn = &notifyConn{Conn: c, closed: l.done}
	return l
}

var errListenerDone = errors.New("connection done")

func (l *oneConnListener) Accept() (net.Conn, error) {
	var c net.Conn
	l.once.Do(func() { c = l.conn })
	if c != nil {
		return c, nil
	}
	<-l.done
	return nil, errListenerDone
}

func (l *oneConnListener) Close() error   { return nil }
func (l *oneConnListener) Addr() net.Addr { return l.addr }

type notifyConn struct {
	net.Conn
	once   sync.Once
	closed chan struct{}
}

func (c *notifyConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() { close(c.closed) })
	return err
}
