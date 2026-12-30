package ingress

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httputil"
	"sync/atomic"
	"time"
)

// Server proxies requests by the current table.
type Server struct {
	table atomic.Pointer[Table]
	next  atomic.Uint64 // round robin over a backend's endpoints
	// fallbackCert is served to SNI names no ingress has a certificate
	// for, as ingress-nginx's fake certificate
	fallbackCert *tls.Certificate
	proxy        *httputil.ReverseProxy
	logf         func(string, ...any)
}

type backendKey struct{}

// NewServer makes a server with an empty table.
func NewServer(logf func(string, ...any)) (*Server, error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	cert, err := selfSigned()
	if err != nil {
		return nil, err
	}
	s := &Server{fallbackCert: cert, logf: logf}
	s.table.Store(Build(Objects{}, ""))
	s.proxy = &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme = "http"
			r.Out.URL.Host = r.In.Context().Value(backendKey{}).(string)
			r.Out.Host = r.In.Host // the backend sees the host asked for
			r.SetXForwarded()
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			s.logf("ingress: %s%s: %v", r.Host, r.URL.Path, err)
			http.Error(w, "502 Bad Gateway", http.StatusBadGateway)
		},
	}
	return s, nil
}

// SetTable routes by t from now on.
func (s *Server) SetTable(t *Table) { s.table.Store(t) }

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	t := s.table.Load()
	if r.TLS == nil && t.answerChallenge(w, r) {
		return
	}
	b := t.route(r.Host, r.URL.Path)
	switch {
	case b == nil:
		http.Error(w, "404 Not Found", http.StatusNotFound)
		return
	case len(b.addrs) == 0:
		http.Error(w, "503 Service Unavailable: no ready endpoints for "+b.name, http.StatusServiceUnavailable)
		return
	}
	addr := b.addrs[s.next.Add(1)%uint64(len(b.addrs))]
	s.proxy.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), backendKey{}, addr)))
}

// TLSConfig picks each connection's certificate by its SNI name.
func (s *Server) TLSConfig() *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if c := s.table.Load().certificate(h.ServerName); c != nil {
			return c, nil
		}
		return s.fallbackCert, nil
	}}
}

// Serve serves HTTP on httpAddr and HTTPS on httpsAddr ("" for none)
// until ctx ends. A port that can't be had is logged, not fatal: the
// node runs on without it.
func (s *Server) Serve(ctx context.Context, httpAddr, httpsAddr string) {
	serve := func(addr string, tlsConf *tls.Config) {
		if addr == "" {
			return
		}
		l, err := net.Listen("tcp", addr)
		if err != nil {
			s.logf("ingress: listen on %s: %v (not served)", addr, err)
			return
		}
		if tlsConf != nil {
			l = tls.NewListener(l, tlsConf)
		}
		srv := &http.Server{Handler: s, ReadHeaderTimeout: 30 * time.Second}
		go func() {
			<-ctx.Done()
			shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = srv.Shutdown(shut)
		}()
		s.logf("ingress: serving on %s", l.Addr())
		if err := srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.logf("ingress: %s: %v", addr, err)
		}
	}
	go serve(httpAddr, nil)
	go serve(httpsAddr, s.TLSConfig())
}

// selfSigned is a throwaway certificate for names without one.
func selfSigned() (*tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("ingress certificate key: %w", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	if err != nil {
		return nil, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "sax k ingress default certificate"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(1, 0, 0), KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, DNSNames: []string{"ingress.local"}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("ingress certificate: %w", err)
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}
