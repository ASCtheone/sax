// Package ingress routes HTTP and HTTPS by Ingress rules to the ready
// endpoints of their Services: the built-in ingress controller every
// sax k node's agent runs.
package ingress

import (
	"cmp"
	"crypto/tls"
	"net"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	networkingv1 "k8s.io/api/networking/v1"
)

// Objects are what a table is built from.
type Objects struct {
	Ingresses []*networkingv1.Ingress
	Classes   []*networkingv1.IngressClass
	Services  []*corev1.Service
	Slices    []*discoveryv1.EndpointSlice
	// Secret is a namespace's TLS secret, nil if there is none
	Secret func(ns, name string) *corev1.Secret
	// Challenges are the pending ACME challenges' key authorizations,
	// by token
	Challenges map[string]string
}

// Table is the routes of the ingresses of a controller's classes.
type Table struct {
	hosts map[string][]route // by host; "" is any host
	// wild are hosts like *.example.com, by their suffix .example.com
	wild       map[string][]route
	fallback   *backend // the oldest ingress's default backend
	certs      map[string]*tls.Certificate
	wildCert   map[string]*tls.Certificate
	challenges map[string]string
}

type route struct {
	path    string
	exact   bool
	backend *backend
}

// backend is a Service port's ready endpoints, "ip:port".
type backend struct {
	name  string // namespace/service:port, for errors
	addrs []string
}

// Build makes the table of the ingresses whose class's controller is
// controller.
func Build(o Objects, controller string) *Table {
	t := &Table{hosts: map[string][]route{}, wild: map[string][]route{}, certs: map[string]*tls.Certificate{}, wildCert: map[string]*tls.Certificate{},
		challenges: o.Challenges}
	ours := map[string]bool{}
	for _, c := range o.Classes {
		if c.Spec.Controller == controller {
			ours[c.Name] = true
		}
	}
	svcs := map[string]*corev1.Service{}
	for _, s := range o.Services {
		svcs[s.Namespace+"/"+s.Name] = s
	}
	ings := slices.Clone(o.Ingresses)
	// older first: the first rule for a host and path wins, as in
	// ingress-nginx
	slices.SortFunc(ings, func(a, b *networkingv1.Ingress) int {
		return cmp.Or(a.CreationTimestamp.Compare(b.CreationTimestamp.Time), cmp.Compare(a.Namespace+"/"+a.Name, b.Namespace+"/"+b.Name))
	})
	for _, ing := range ings {
		if ing.DeletionTimestamp != nil || ing.Spec.IngressClassName == nil || !ours[*ing.Spec.IngressClassName] {
			continue
		}
		resolve := func(b *networkingv1.IngressBackend) *backend { return resolveBackend(ing.Namespace, b, svcs, o.Slices) }
		if b := ing.Spec.DefaultBackend; b != nil && t.fallback == nil {
			t.fallback = resolve(b)
		}
		for _, r := range ing.Spec.Rules {
			if r.HTTP == nil {
				continue
			}
			for _, p := range r.HTTP.Paths {
				rt := route{path: p.Path, exact: p.PathType != nil && *p.PathType == networkingv1.PathTypeExact, backend: resolve(&p.Backend)}
				if suffix, ok := strings.CutPrefix(r.Host, "*"); ok {
					t.wild[suffix] = append(t.wild[suffix], rt)
				} else {
					t.hosts[strings.ToLower(r.Host)] = append(t.hosts[strings.ToLower(r.Host)], rt)
				}
			}
		}
		for _, tl := range ing.Spec.TLS {
			if tl.SecretName == "" || o.Secret == nil {
				continue
			}
			cert := certOf(o.Secret(ing.Namespace, tl.SecretName))
			if cert == nil {
				continue
			}
			for _, h := range tl.Hosts {
				m := t.certs
				if suffix, ok := strings.CutPrefix(h, "*"); ok {
					m, h = t.wildCert, suffix
				}
				if _, taken := m[strings.ToLower(h)]; !taken {
					m[strings.ToLower(h)] = cert
				}
			}
		}
	}
	for _, m := range []map[string][]route{t.hosts, t.wild} {
		for h, rs := range m {
			// exact before prefix, then the longest path first; stable,
			// so the older of two the same stays first
			slices.SortStableFunc(rs, func(a, b route) int {
				if a.exact != b.exact {
					if a.exact {
						return -1
					}
					return 1
				}
				return cmp.Compare(len(b.path), len(a.path))
			})
			m[h] = rs
		}
	}
	return t
}

// certOf is a kubernetes.io/tls secret's certificate.
func certOf(s *corev1.Secret) *tls.Certificate {
	if s == nil {
		return nil
	}
	c, err := tls.X509KeyPair(s.Data[corev1.TLSCertKey], s.Data[corev1.TLSPrivateKeyKey])
	if err != nil {
		return nil
	}
	return &c
}

// resolveBackend is the ready endpoints of the service port b names.
func resolveBackend(ns string, b *networkingv1.IngressBackend, svcs map[string]*corev1.Service, eps []*discoveryv1.EndpointSlice) *backend {
	if b.Service == nil {
		return &backend{name: ns + "/?"}
	}
	port := b.Service.Port.Name
	if port == "" {
		port = strconv.Itoa(int(b.Service.Port.Number))
	}
	out := &backend{name: ns + "/" + b.Service.Name + ":" + port}
	svc := svcs[ns+"/"+b.Service.Name]
	if svc == nil {
		return out
	}
	var sp *corev1.ServicePort
	for i := range svc.Spec.Ports {
		p := &svc.Spec.Ports[i]
		if p.Protocol == corev1.ProtocolTCP && (b.Service.Port.Name != "" && p.Name == b.Service.Port.Name || b.Service.Port.Number != 0 && p.Port == b.Service.Port.Number) {
			sp = p
		}
	}
	if sp == nil {
		return out
	}
	seen := map[string]bool{}
	for _, s := range eps {
		if s.Namespace != ns || s.Labels[discoveryv1.LabelServiceName] != svc.Name || s.AddressType == discoveryv1.AddressTypeFQDN {
			continue
		}
		for _, p := range s.Ports {
			if p.Port == nil || (p.Name != nil && *p.Name != sp.Name) || (p.Name == nil && sp.Name != "") ||
				(p.Protocol != nil && *p.Protocol != corev1.ProtocolTCP) {
				continue
			}
			for _, e := range s.Endpoints {
				if e.Conditions.Ready != nil && !*e.Conditions.Ready {
					continue
				}
				for _, a := range e.Addresses {
					addr := net.JoinHostPort(a, strconv.Itoa(int(*p.Port)))
					if !seen[addr] {
						seen[addr] = true
						out.addrs = append(out.addrs, addr)
					}
				}
			}
		}
	}
	slices.Sort(out.addrs)
	return out
}

// Route is the backend for a request's host and path, nil if no rule
// (nor default backend) takes it.
func (t *Table) route(host, path string) *backend {
	host = strings.ToLower(host)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if b := match(t.hosts[host], path); b != nil {
		return b
	}
	if i := strings.IndexByte(host, '.'); i > 0 {
		if b := match(t.wild[host[i:]], path); b != nil {
			return b
		}
	}
	if b := match(t.hosts[""], path); b != nil {
		return b
	}
	return t.fallback
}

func match(rs []route, path string) *backend {
	for _, r := range rs {
		if r.exact && path == r.path || !r.exact && prefixMatch(r.path, path) {
			return r.backend
		}
	}
	return nil
}

// prefixMatch is Kubernetes' Prefix: by path elements, so /foo matches
// /foo, /foo/ and /foo/bar, not /foobar.
func prefixMatch(prefix, path string) bool {
	prefix = strings.TrimSuffix(prefix, "/")
	if prefix == "" {
		return true
	}
	rest, ok := strings.CutPrefix(path, prefix)
	return ok && (rest == "" || rest[0] == '/')
}

// certificate is the certificate for an SNI name, nil if none.
func (t *Table) certificate(name string) *tls.Certificate {
	name = strings.ToLower(name)
	if c := t.certs[name]; c != nil {
		return c
	}
	if i := strings.IndexByte(name, '.'); i > 0 {
		return t.wildCert[name[i:]]
	}
	return nil
}
