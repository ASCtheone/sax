// Package clusterdns is sax k's cluster DNS, served by each node's
// agent to its pods: services' and pods' names under the cluster domain,
// as Kubernetes' DNS specification has them, and every other name
// forwarded to the node's own resolvers.
package clusterdns

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/miekg/dns"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/labels"
	corelisters "k8s.io/client-go/listers/core/v1"
	discoverylisters "k8s.io/client-go/listers/discovery/v1"
)

// DefaultDomain is the cluster's DNS domain.
const DefaultDomain = "cluster.local"

// ttl is the cluster's records' time to live, in seconds: short, as
// services and pods come and go.
const ttl = 5

// Server answers DNS queries for the cluster.
type Server struct {
	domain    string // "cluster.local."
	services  corelisters.ServiceLister
	slices    discoverylisters.EndpointSliceLister
	upstreams []string // host:port
	client    *dns.Client
}

// New is a server for domain from the listers' caches, forwarding other
// names to upstreams (host:port).
func New(domain string, services corelisters.ServiceLister, slices discoverylisters.EndpointSliceLister, upstreams []string) *Server {
	if domain == "" {
		domain = DefaultDomain
	}
	return &Server{domain: dns.Fqdn(strings.ToLower(domain)), services: services, slices: slices, upstreams: upstreams,
		client: &dns.Client{Timeout: 2 * time.Second}}
}

// Serve answers on addr, over UDP and TCP, until ctx ends; ready gets
// the addresses it listens on.
func (s *Server) Serve(ctx context.Context, pc net.PacketConn, l net.Listener) error {
	udp := &dns.Server{PacketConn: pc, Handler: s}
	tcp := &dns.Server{Listener: l, Handler: s}
	errs := make(chan error, 2)
	go func() { errs <- udp.ActivateAndServe() }()
	go func() { errs <- tcp.ActivateAndServe() }()
	select {
	case <-ctx.Done():
		_ = udp.Shutdown()
		_ = tcp.Shutdown()
		return nil
	case err := <-errs:
		_ = udp.Shutdown()
		_ = tcp.Shutdown()
		return err
	}
}

// ServeDNS implements dns.Handler.
func (s *Server) ServeDNS(w dns.ResponseWriter, r *dns.Msg) {
	if len(r.Question) != 1 {
		m := new(dns.Msg)
		m.SetRcode(r, dns.RcodeFormatError)
		_ = w.WriteMsg(m)
		return
	}
	q := r.Question[0]
	name := strings.ToLower(q.Name)
	switch {
	case name == s.domain || strings.HasSuffix(name, "."+s.domain):
		_ = w.WriteMsg(s.answer(r, q, strings.TrimSuffix(strings.TrimSuffix(name, s.domain), ".")))
	case q.Qtype == dns.TypePTR && strings.HasSuffix(name, ".in-addr.arpa.") && s.ptr(name) != "":
		m := reply(r)
		m.Answer = append(m.Answer, &dns.PTR{Hdr: hdr(q.Name, dns.TypePTR), Ptr: s.ptr(name)})
		_ = w.WriteMsg(m)
	default:
		_ = w.WriteMsg(s.forward(r, w.RemoteAddr()))
	}
}

func reply(r *dns.Msg) *dns.Msg {
	m := new(dns.Msg)
	m.SetReply(r)
	m.Authoritative, m.RecursionAvailable = true, true
	return m
}

func hdr(name string, t uint16) dns.RR_Header {
	return dns.RR_Header{Name: name, Rrtype: t, Class: dns.ClassINET, Ttl: ttl}
}

// answer answers a name in the cluster domain; rel is the name without
// it, e.g. "web.default.svc".
func (s *Server) answer(r *dns.Msg, q dns.Question, rel string) *dns.Msg {
	m := reply(r)
	ips, cname, srvs, found := s.lookup(rel)
	if !found {
		m.Rcode = dns.RcodeNameError
		m.Ns = []dns.RR{s.soa()}
		return m
	}
	switch {
	case cname != "":
		m.Answer = append(m.Answer, &dns.CNAME{Hdr: hdr(q.Name, dns.TypeCNAME), Target: dns.Fqdn(cname)})
	case q.Qtype == dns.TypeA || q.Qtype == dns.TypeANY:
		for _, ip := range ips {
			m.Answer = append(m.Answer, &dns.A{Hdr: hdr(q.Name, dns.TypeA), A: net.IP(ip.AsSlice())})
		}
	case q.Qtype == dns.TypeSRV:
		for _, srv := range srvs {
			srv.Hdr = hdr(q.Name, dns.TypeSRV)
			m.Answer = append(m.Answer, srv)
		}
	}
	if len(m.Answer) == 0 {
		m.Ns = []dns.RR{s.soa()} // the name is there, without that type
	}
	return m
}

func (s *Server) soa() dns.RR {
	return &dns.SOA{Hdr: hdr(s.domain, dns.TypeSOA), Ns: "ns.dns." + s.domain, Mbox: "hostmaster." + s.domain,
		Serial: 1, Refresh: 7200, Retry: 1800, Expire: 86400, Minttl: ttl}
}

// lookup finds a name in the cluster: a service's (A, SRV, or CNAME for
// an external name), a headless service's endpoint's, or a pod's.
func (s *Server) lookup(rel string) (ips []netip.Addr, cname string, srvs []*dns.SRV, found bool) {
	parts := strings.Split(rel, ".")
	n := len(parts)
	switch {
	case n == 3 && parts[2] == "pod":
		ip, err := netip.ParseAddr(strings.ReplaceAll(parts[0], "-", "."))
		if err != nil || !ip.Is4() {
			return nil, "", nil, false
		}
		return []netip.Addr{ip}, "", nil, true
	case n == 3 && parts[2] == "svc":
		svc, err := s.services.Services(parts[1]).Get(parts[0])
		if err != nil {
			return nil, "", nil, false
		}
		if svc.Spec.Type == corev1.ServiceTypeExternalName {
			return nil, svc.Spec.ExternalName, nil, true
		}
		target := dns.Fqdn(rel + "." + s.domain)
		for _, p := range svc.Spec.Ports {
			if p.Name != "" {
				srvs = append(srvs, &dns.SRV{Priority: 0, Weight: 100, Port: uint16(p.Port), Target: target})
			}
		}
		if ip, err := netip.ParseAddr(svc.Spec.ClusterIP); err == nil {
			return []netip.Addr{ip}, "", srvs, true
		}
		for _, ep := range s.endpoints(parts[1], parts[0]) {
			ips = append(ips, ep.ip)
		}
		return ips, "", srvs, true
	case n == 4 && parts[3] == "svc": // a headless service's endpoint, by hostname
		for _, ep := range s.endpoints(parts[2], parts[1]) {
			if ep.hostname == parts[0] {
				return []netip.Addr{ep.ip}, "", nil, true
			}
		}
	case n == 5 && parts[4] == "svc" && strings.HasPrefix(parts[0], "_") && strings.HasPrefix(parts[1], "_"):
		svc, err := s.services.Services(parts[3]).Get(parts[2])
		if err != nil {
			return nil, "", nil, false
		}
		target := dns.Fqdn(strings.Join(parts[2:], ".") + "." + s.domain)
		for _, p := range svc.Spec.Ports {
			if "_"+p.Name == parts[0] && "_"+strings.ToLower(string(p.Protocol)) == parts[1] {
				return nil, "", []*dns.SRV{{Priority: 0, Weight: 100, Port: uint16(p.Port), Target: target}}, true
			}
		}
	case n <= 2 && (n == 1 && parts[0] == "" || parts[n-1] == "svc" || parts[n-1] == "pod"):
		return nil, "", nil, true // the domain's own names
	}
	return nil, "", nil, false
}

type endpoint struct {
	ip       netip.Addr
	hostname string
}

// endpoints are a service's ready IPv4 endpoints, in order.
func (s *Server) endpoints(ns, svc string) []endpoint {
	eps, err := s.slices.EndpointSlices(ns).List(labels.SelectorFromSet(labels.Set{discoveryv1.LabelServiceName: svc}))
	if err != nil {
		return nil
	}
	seen := map[netip.Addr]bool{}
	var out []endpoint
	for _, es := range eps {
		if es.AddressType != discoveryv1.AddressTypeIPv4 {
			continue
		}
		for _, ep := range es.Endpoints {
			if ep.Conditions.Ready != nil && !*ep.Conditions.Ready || len(ep.Addresses) == 0 {
				continue
			}
			ip, err := netip.ParseAddr(ep.Addresses[0])
			if err != nil || seen[ip] {
				continue
			}
			seen[ip] = true
			e := endpoint{ip: ip}
			if ep.Hostname != nil {
				e.hostname = *ep.Hostname
			}
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ip.Less(out[j].ip) })
	return out
}

// ptr is the service a reverse name's cluster IP is, if one is.
func (s *Server) ptr(name string) string {
	parts := strings.Split(strings.TrimSuffix(name, ".in-addr.arpa."), ".")
	if len(parts) != 4 {
		return ""
	}
	ip, err := netip.ParseAddr(parts[3] + "." + parts[2] + "." + parts[1] + "." + parts[0])
	if err != nil {
		return ""
	}
	svcs, err := s.services.List(labels.Everything())
	if err != nil {
		return ""
	}
	for _, svc := range svcs {
		if svc.Spec.ClusterIP == ip.String() {
			return dns.Fqdn(fmt.Sprintf("%s.%s.svc.%s", svc.Name, svc.Namespace, strings.TrimSuffix(s.domain, ".")))
		}
	}
	return ""
}

// forward asks the upstreams in turn, over the network the query came by.
func (s *Server) forward(r *dns.Msg, from net.Addr) *dns.Msg {
	c := *s.client
	if _, ok := from.(*net.TCPAddr); ok {
		c.Net = "tcp"
	}
	for _, up := range s.upstreams {
		resp, _, err := c.Exchange(r, up)
		if err == nil {
			return resp
		}
	}
	m := new(dns.Msg)
	m.SetRcode(r, dns.RcodeServerFailure)
	return m
}

// Upstreams are the nameservers in a resolv.conf's text, as host:port,
// leaving out loopback ones (systemd-resolved's stub: pods can't reach
// it); see UpstreamFiles for where to read them.
func Upstreams(resolvConf string) []string { return nameservers(resolvConf, false) }

// LoopbackUpstreams are a resolv.conf's loopback nameservers, as
// host:port: for a forwarder on the node itself, which reaches them (in a
// node that is a container, Docker's 127.0.0.11 is often the only one).
func LoopbackUpstreams(resolvConf string) []string { return nameservers(resolvConf, true) }

func nameservers(resolvConf string, loopback bool) []string {
	var out []string
	for _, line := range strings.Split(resolvConf, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || f[0] != "nameserver" {
			continue
		}
		ip, err := netip.ParseAddr(f[1])
		if err != nil || ip.IsLoopback() != loopback {
			continue
		}
		out = append(out, net.JoinHostPort(ip.String(), strconv.Itoa(53)))
	}
	return out
}

// UpstreamFiles are where a node's upstream resolvers are, in order:
// systemd-resolved's list of real servers first.
var UpstreamFiles = []string{"/run/systemd/resolve/resolv.conf", "/etc/resolv.conf"}
