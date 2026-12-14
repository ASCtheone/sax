package egress

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"time"

	"golang.org/x/net/http/httpguts"
)

const (
	// a CA lasts as long as its network (its key is in memory and it is
	// name-constrained to the network's credential hosts)
	caLifetime   = 20 * 365 * 24 * time.Hour
	leafLifetime = 7 * 24 * time.Hour
	// leafRenew renews a cached leaf this long before it expires.
	leafRenew = time.Hour
	// MaxCredentials caps one sandbox's credential rules.
	MaxCredentials = 64
	maxValueBytes  = 16 << 10
)

// CA is a sandbox's certificate authority: the proxy signs, with it, a
// certificate for each host it intercepts. Its key never leaves memory.
type CA struct {
	cert *x509.Certificate
	key  crypto.Signer
	pem  []byte
}

// NewCA makes a CA named name. With hosts, it may only sign for those
// names (a name constraint), so even its key can't impersonate others.
func NewCA(name string, hosts ...string) (*CA, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("CA key: %w", err)
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          serial(),
		Subject:               pkix.Name{CommonName: name, Organization: []string{"sax sandbox"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(caLifetime),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	if len(hosts) > 0 {
		constrain(tmpl, hosts)
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		return nil, fmt.Errorf("CA certificate: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &CA{cert: cert, key: key, pem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}, nil
}

// constrain limits tmpl to signing for hosts. A name type with no
// permitted entry would be unconstrained, so it is excluded outright.
func constrain(tmpl *x509.Certificate, hosts []string) {
	tmpl.PermittedDNSDomainsCritical = true
	for _, h := range hosts {
		if a, err := netip.ParseAddr(h); err == nil {
			bits := a.BitLen()
			tmpl.PermittedIPRanges = append(tmpl.PermittedIPRanges, &net.IPNet{IP: a.AsSlice(), Mask: net.CIDRMask(bits, bits)})
		} else {
			tmpl.PermittedDNSDomains = append(tmpl.PermittedDNSDomains, h)
		}
	}
	if len(tmpl.PermittedIPRanges) == 0 {
		tmpl.ExcludedIPRanges = []*net.IPNet{
			{IP: net.IPv4zero.To4(), Mask: net.CIDRMask(0, 32)},
			{IP: net.IPv6zero, Mask: net.CIDRMask(0, 128)},
		}
	}
	if len(tmpl.PermittedDNSDomains) == 0 {
		tmpl.ExcludedDNSDomains = []string{""} // every name
	}
}

func serial() *big.Int {
	n, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	return n
}

// PEM is the CA certificate, for the sandbox to trust.
func (ca *CA) PEM() []byte { return ca.pem }

// Pool is a pool holding only the CA.
func (ca *CA) Pool() *x509.CertPool {
	p := x509.NewCertPool()
	p.AddCert(ca.cert)
	return p
}

// Leaf signs a certificate for host (a name or an address).
func (ca *CA) Leaf(host string) (*tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: serial(),
		Subject:      pkix.Name{CommonName: host},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     earliest(now.Add(leafLifetime), ca.cert.NotAfter),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if a, err := netip.ParseAddr(host); err == nil {
		tmpl.IPAddresses = []net.IP{a.AsSlice()}
	} else {
		tmpl.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, key.Public(), ca.key)
	if err != nil {
		return nil, fmt.Errorf("certificate for %s: %w", host, err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &tls.Certificate{Certificate: [][]byte{der, ca.cert.Raw}, PrivateKey: key, Leaf: leaf}, nil
}

// Credential is a header the proxy sets on requests to Host:Port. The
// sandbox never sees Value: the proxy ends its TLS there and adds it on
// the way out.
type Credential struct {
	Host   string
	Port   int
	Header string
	Value  string

	withheld bool // the engine lost it: refuse the host
}

// Credentials are a sandbox's credential rules and the CA that signs for
// their hosts.
type Credentials struct {
	ca    *CA
	rules map[string]Credential // by host:port

	mu     sync.Mutex
	leaves map[string]*tls.Certificate
}

// reserved are headers a credential can't set: they steer the request or
// the connection, not authenticate it.
var reserved = map[string]bool{"Host": true, "Connection": true, "Content-Length": true, "Transfer-Encoding": true,
	"Te": true, "Trailer": true, "Upgrade": true, "Keep-Alive": true, "Proxy-Authorization": true,
	"Proxy-Authenticate": true, "Proxy-Connection": true}

// CheckCredentials reports the first problem with rules (none: nil).
func CheckCredentials(rules []Credential) error {
	_, err := NewCredentials(nil, rules)
	return err
}

// NewCredentials checks rules and pairs them with ca.
func NewCredentials(ca *CA, rules []Credential) (*Credentials, error) {
	if len(rules) > MaxCredentials {
		return nil, fmt.Errorf("%d credentials: at most %d", len(rules), MaxCredentials)
	}
	c := &Credentials{ca: ca, rules: map[string]Credential{}, leaves: map[string]*tls.Certificate{}}
	for _, r := range rules {
		host, ok := NormalizeHost(r.Host)
		if !ok || host == "" {
			return nil, fmt.Errorf("credential host %q: not a host name or address", r.Host)
		}
		if r.Port < 1 || r.Port > 65535 {
			return nil, fmt.Errorf("credential for %s: port %d", host, r.Port)
		}
		name := http.CanonicalHeaderKey(r.Header)
		if !httpguts.ValidHeaderFieldName(r.Header) || reserved[name] {
			return nil, fmt.Errorf("credential for %s: header %q can't be set", host, r.Header)
		}
		if r.Value == "" || len(r.Value) > maxValueBytes || !httpguts.ValidHeaderFieldValue(r.Value) {
			return nil, fmt.Errorf("credential for %s: the value is empty, too long or not a valid header value", host)
		}
		key := net.JoinHostPort(host, strconv.Itoa(r.Port))
		if _, dup := c.rules[key]; dup {
			return nil, fmt.Errorf("two credentials for %s", key)
		}
		c.rules[key] = Credential{Host: host, Port: r.Port, Header: name, Value: r.Value}
	}
	return c, nil
}

// Withheld are credentials for targets (host:port) that the proxy should
// have but lost, as when the engine restarted (they live in memory only):
// their hosts are refused rather than reached without them.
func Withheld(targets []string) (*Credentials, error) {
	c := &Credentials{rules: map[string]Credential{}, leaves: map[string]*tls.Certificate{}}
	for _, t := range targets {
		h, ps, err := net.SplitHostPort(t)
		port, perr := strconv.Atoi(ps)
		host, ok := NormalizeHost(h)
		if err != nil || perr != nil || !ok || port < 1 || port > 65535 {
			return nil, fmt.Errorf("credential target %q: want host:port", t)
		}
		c.rules[net.JoinHostPort(host, ps)] = Credential{Host: host, Port: port, withheld: true}
	}
	return c, nil
}

// lookup is the credential for host:port (host normalized), or nil.
func (c *Credentials) lookup(host string, port int) *Credential {
	if c == nil {
		return nil
	}
	if r, ok := c.rules[net.JoinHostPort(host, strconv.Itoa(port))]; ok {
		return &r
	}
	return nil
}

// Hosts are the hosts with a credential, sorted.
func (c *Credentials) Hosts() []string {
	seen := map[string]bool{}
	var out []string
	for _, r := range c.rules {
		if !seen[r.Host] {
			seen[r.Host] = true
			out = append(out, r.Host)
		}
	}
	slices.Sort(out)
	return out
}

// leaf is host's certificate, signed once and renewed before it expires.
func (c *Credentials) leaf(host string) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if l, ok := c.leaves[host]; ok && time.Now().Before(l.Leaf.NotAfter.Add(-leafRenew)) {
		return l, nil
	}
	l, err := c.ca.Leaf(host)
	if err != nil {
		return nil, err
	}
	c.leaves[host] = l
	return l, nil
}

func earliest(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
