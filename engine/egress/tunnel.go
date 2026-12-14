package egress

import (
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

const defaultIdleTimeout = 10 * time.Minute

// connect tunnels a CONNECT request.
func (p *Proxy) connect(w http.ResponseWriter, r *http.Request) {
	target := r.Host
	if c := p.creds.Load(); c != nil {
		host, port, err := p.checkHost(target)
		if err != nil {
			p.deny(w, r, err)
			return
		}
		if cred := c.lookup(host, port); cred != nil {
			if cred.withheld {
				p.deny(w, r, &DeniedError{Target: target, Reason: "its credential is gone (the engine restarted): re-run the sandbox"})
				return
			}
			p.intercept(w, r, c, host, port, *cred)
			return
		}
	}
	up, err := p.dial(r.Context(), "tcp", target)
	if err != nil {
		p.dialError(w, r, err)
		return
	}
	p.decide(Decision{Action: "allow", Method: http.MethodConnect, Target: target, Client: r.RemoteAddr})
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
	if !p.track(down, up) { // the proxy is shutting down
		return
	}
	defer p.untrack(down, up)
	_ = down.SetDeadline(time.Time{}) // the server's deadlines no longer apply
	if _, err := io.WriteString(down, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		closeBoth(down, up)
		return
	}
	if n := buf.Reader.Buffered(); n > 0 { // bytes the client sent early
		b, _ := buf.Reader.Peek(n)
		if _, err := up.Write(b); err != nil {
			closeBoth(down, up)
			return
		}
	}
	splice(down, up, p.idleTimeout())
}

func (p *Proxy) idleTimeout() time.Duration {
	if p.IdleTimeout > 0 {
		return p.IdleTimeout
	}
	return defaultIdleTimeout
}

// track records a tunnel's two sides so Close can end them; false (and
// both closed) once the proxy is closed.
func (p *Proxy) track(conns ...net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		closeBoth(conns...)
		return false
	}
	if p.tunnels == nil {
		p.tunnels = map[net.Conn]struct{}{}
	}
	for _, c := range conns {
		p.tunnels[c] = struct{}{}
	}
	return true
}

func (p *Proxy) untrack(conns ...net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range conns {
		delete(p.tunnels, c)
	}
}

// Close ends every open tunnel and the connections kept to credential
// hosts; later tunnels are refused. The server serving p is closed
// separately.
func (p *Proxy) Close() {
	p.once.Do(p.init)
	defer p.upstream.CloseIdleConnections()
	p.mu.Lock()
	p.closed = true
	conns := make([]net.Conn, 0, len(p.tunnels))
	for c := range p.tunnels {
		conns = append(conns, c)
	}
	p.tunnels = nil
	p.mu.Unlock()
	closeBoth(conns...)
}

// Tunnels is the number of open tunnels.
func (p *Proxy) Tunnels() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.tunnels) / 2
}

func closeBoth(conns ...net.Conn) {
	for _, c := range conns {
		_ = c.Close()
	}
}

// splice copies both ways, passing half-closes, until both sides are done
// or nothing moved either way for idle.
func splice(a, b net.Conn, idle time.Duration) {
	var last atomic.Int64
	last.Store(time.Now().UnixNano())
	var wg sync.WaitGroup
	wg.Add(2)
	go copyIdle(a, b, idle, &last, &wg)
	go copyIdle(b, a, idle, &last, &wg)
	wg.Wait()
	closeBoth(a, b)
}

// copyIdle copies src to dst; a read that waits idle while the other
// direction is quiet too ends the tunnel.
func copyIdle(dst, src net.Conn, idle time.Duration, last *atomic.Int64, wg *sync.WaitGroup) {
	defer wg.Done()
	buf := make([]byte, 32<<10)
	for {
		_ = src.SetReadDeadline(time.Now().Add(idle))
		n, err := src.Read(buf)
		if n > 0 {
			last.Store(time.Now().UnixNano())
			_ = dst.SetWriteDeadline(time.Now().Add(idle))
			if _, werr := dst.Write(buf[:n]); werr != nil {
				closeBoth(dst, src)
				return
			}
		}
		if errors.Is(err, os.ErrDeadlineExceeded) {
			if time.Since(time.Unix(0, last.Load())) < idle {
				continue // the other way is busy
			}
			closeBoth(dst, src)
			return
		}
		if err != nil {
			if cw, ok := dst.(interface{ CloseWrite() error }); ok {
				_ = cw.CloseWrite()
			} else {
				_ = dst.Close()
			}
			return
		}
	}
}

// limitListener accepts at most n connections at a time.
type limitListener struct {
	net.Listener
	sem chan struct{}
}

// LimitListener caps ln's concurrent connections at n.
func LimitListener(ln net.Listener, n int) net.Listener {
	return &limitListener{Listener: ln, sem: make(chan struct{}, n)}
}

func (l *limitListener) Accept() (net.Conn, error) {
	l.sem <- struct{}{}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.sem
		return nil, err
	}
	return &limitConn{Conn: c, release: func() { <-l.sem }}, nil
}

type limitConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *limitConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}

// CloseWrite passes half-closes through to TCP connections.
func (c *limitConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return c.Close()
}
