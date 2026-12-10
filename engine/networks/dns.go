package networks

import (
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"
)

const (
	dnsTTL            = 600 // what Docker's embedded DNS answers with
	dnsForwardTimeout = 5 * time.Second
)

// Resolver finds the addresses of name as seen by the container at src
// on network netID; ok is false when name is no container.
type Resolver func(netID string, src netip.Addr, name string) (addrs []netip.Addr, ok bool)

// dnsServer answers container names on each user-defined network's
// gateway and forwards everything else to the host's resolvers.
type dnsServer struct {
	mu       sync.Mutex
	resolve  Resolver
	upstream []string // host:port
	search   []string // the host's search domains, lower case, no dots around
	port     string
	servers  map[string]*listeners // by network ID
}

type listeners struct {
	srvs []*dns.Server
	pc   net.PacketConn
	ln   net.Listener
}

func newDNSServer(upstream []string, port string) *dnsServer {
	return &dnsServer{upstream: upstream, port: port, servers: map[string]*listeners{}}
}

// lookupNames is name, then name without each search domain: containers
// copy the host's search domains, and some resolvers (busybox nslookup)
// only ask for the suffixed name.
func (d *dnsServer) lookupNames(name string) []string {
	out := []string{name}
	for _, s := range d.search {
		if base, ok := strings.CutSuffix(name, "."+s); ok && base != "" {
			out = append(out, base)
		}
	}
	return out
}

func (d *dnsServer) setResolver(r Resolver) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.resolve = r
}

func (d *dnsServer) resolver() Resolver {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.resolve
}

// ensure serves n on its gateway; the bridge (and so the gateway
// address) exists once a container joined n.
func (d *dnsServer) ensure(n Network) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, ok := d.servers[n.ID]; ok {
		return nil
	}
	addr := net.JoinHostPort(n.Gateway.String(), d.port)
	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		pc.Close()
		return err
	}
	h := &dnsHandler{d: d, net: n}
	srvs := []*dns.Server{{PacketConn: pc, Handler: h}, {Listener: ln, Handler: h}}
	for _, s := range srvs {
		go func(s *dns.Server) { _ = s.ActivateAndServe() }(s)
	}
	d.servers[n.ID] = &listeners{srvs: srvs, pc: pc, ln: ln}
	return nil
}

// stop ends a network's server. The sockets are closed directly: a
// Shutdown that races the serve goroutine's start does not close them.
func (d *dnsServer) stop(netID string) {
	d.mu.Lock()
	l := d.servers[netID]
	delete(d.servers, netID)
	d.mu.Unlock()
	if l == nil {
		return
	}
	for _, s := range l.srvs {
		_ = s.Shutdown()
	}
	_ = l.pc.Close()
	_ = l.ln.Close()
}

func (d *dnsServer) stopAll() {
	d.mu.Lock()
	ids := make([]string, 0, len(d.servers))
	for id := range d.servers {
		ids = append(ids, id)
	}
	d.mu.Unlock()
	for _, id := range ids {
		d.stop(id)
	}
}

type dnsHandler struct {
	d   *dnsServer
	net Network
}

func (h *dnsHandler) ServeDNS(w dns.ResponseWriter, req *dns.Msg) {
	if len(req.Question) == 1 {
		if resp := h.answer(w.RemoteAddr(), req); resp != nil {
			_ = w.WriteMsg(resp)
			return
		}
	}
	if h.net.Internal { // no way out of an internal network
		_ = w.WriteMsg(new(dns.Msg).SetRcode(req, dns.RcodeNameError))
		return
	}
	_ = w.WriteMsg(h.forward(w.RemoteAddr(), req))
}

// answer resolves a container name, or returns nil to forward.
func (h *dnsHandler) answer(from net.Addr, req *dns.Msg) *dns.Msg {
	q := req.Question[0]
	if q.Qclass != dns.ClassINET || (q.Qtype != dns.TypeA && q.Qtype != dns.TypeAAAA) {
		return nil
	}
	resolve := h.d.resolver()
	if resolve == nil {
		return nil
	}
	var addrs []netip.Addr
	ok := false
	for _, name := range h.d.lookupNames(strings.TrimSuffix(strings.ToLower(q.Name), ".")) {
		if addrs, ok = resolve(h.net.ID, remoteIP(from), name); ok {
			break
		}
	}
	if !ok {
		return nil
	}
	resp := new(dns.Msg).SetReply(req)
	resp.Authoritative, resp.RecursionAvailable = true, true
	if q.Qtype == dns.TypeA { // containers have no IPv6: AAAA is empty
		for _, a := range addrs {
			resp.Answer = append(resp.Answer, &dns.A{
				Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: dnsTTL},
				A:   a.AsSlice(),
			})
		}
	}
	return resp
}

func (h *dnsHandler) forward(from net.Addr, req *dns.Msg) *dns.Msg {
	proto := "udp"
	if _, ok := from.(*net.TCPAddr); ok {
		proto = "tcp"
	}
	c := &dns.Client{Net: proto, Timeout: dnsForwardTimeout}
	for _, up := range h.d.upstream {
		if resp, _, err := c.Exchange(req, up); err == nil {
			return resp
		}
	}
	return new(dns.Msg).SetRcode(req, dns.RcodeServerFailure)
}

func remoteIP(a net.Addr) netip.Addr {
	var ip net.IP
	switch v := a.(type) {
	case *net.UDPAddr:
		ip = v.IP
	case *net.TCPAddr:
		ip = v.IP
	}
	addr, _ := netip.AddrFromSlice(ip)
	return addr.Unmap()
}

// Upstreams reads the host's non-loopback nameservers from resolv.conf.
func Upstreams(resolvConf []byte) []string {
	var out []string
	for _, ns := range nameservers(resolvConf) {
		out = append(out, net.JoinHostPort(ns, "53"))
	}
	return out
}

func nameservers(resolvConf []byte) []string {
	var out []string
	for _, line := range strings.Split(string(resolvConf), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && f[0] == "nameserver" {
			if a, err := netip.ParseAddr(f[1]); err == nil && !a.IsLoopback() {
				out = append(out, a.String())
			}
		}
	}
	return out
}

// searchDomains lists the domains of resolv.conf's search and domain lines.
func searchDomains(resolvConf []byte) []string {
	var out []string
	for _, line := range searchLines(resolvConf) {
		for _, d := range strings.Fields(line)[1:] {
			if d = strings.Trim(strings.ToLower(d), "."); d != "" {
				out = append(out, d)
			}
		}
	}
	return out
}

func searchLines(resolvConf []byte) []string {
	var out []string
	for _, line := range strings.Split(string(resolvConf), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && (f[0] == "search" || f[0] == "domain") {
			out = append(out, line)
		}
	}
	return out
}
