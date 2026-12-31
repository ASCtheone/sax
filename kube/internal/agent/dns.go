package agent

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	corelisters "k8s.io/client-go/listers/core/v1"
	discoverylisters "k8s.io/client-go/listers/discovery/v1"

	"github.com/asc/sax/kube/internal/clusterdns"
)

// The cluster DNS: each node's agent serves it to its pods, on the pod
// network's tunnel address (the engine's own DNS has the bridge gateway).
const (
	dnsPort = "53"
	// maxSearch is how many search domains a resolv.conf takes, as glibc.
	maxSearch = 6
)

// startDNS serves the cluster's names to the node's pods.
func (a *Agent) startDNS(ctx context.Context, svcs corelisters.ServiceLister, eps discoverylisters.EndpointSliceLister) error {
	addr := a.opts.DNSListen
	if addr == "" {
		addr = net.JoinHostPort(a.podCIDR.Masked().Addr().String(), dnsPort)
	}
	var pc net.PacketConn
	var l net.Listener
	var err error
	for range 50 { // the tunnel's address comes with its first sync
		if pc, err = net.ListenPacket("udp", addr); err == nil {
			if l, err = net.Listen("tcp", pc.LocalAddr().String()); err == nil {
				break
			}
			pc.Close()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	if err != nil {
		return fmt.Errorf("cluster DNS on %s: %w", addr, err)
	}
	ap, _ := netip.ParseAddrPort(pc.LocalAddr().String())
	a.dnsAddr = ap
	s := clusterdns.New(a.opts.ClusterDomain, svcs, eps, a.upstreams())
	go func() {
		if err := s.Serve(ctx, pc, l); err != nil && ctx.Err() == nil {
			a.logf("cluster DNS: %v", err)
		}
	}()
	a.logf("cluster DNS on %s for %s", ap, a.opts.ClusterDomain)
	return nil
}

// upstreams are where the cluster DNS forwards other names: the node's
// resolvers; its loopback ones only when it has no other (a node that is
// a container, with Docker's 127.0.0.11): the agent, unlike a pod,
// reaches those. Without either, pods resolved no name outside the
// cluster (Argo CD could not reach github.com).
func (a *Agent) upstreams() []string {
	if ups := clusterdns.Upstreams(a.hostResolvConf()); len(ups) > 0 {
		return ups
	}
	for _, f := range a.resolvConfFiles() {
		if b, err := os.ReadFile(f); err == nil {
			if ups := clusterdns.LoopbackUpstreams(string(b)); len(ups) > 0 {
				return ups
			}
		}
	}
	return nil
}

func (a *Agent) resolvConfFiles() []string {
	if a.opts.ResolvConf != "" {
		return []string{a.opts.ResolvConf}
	}
	return clusterdns.UpstreamFiles
}

// hostResolvConf is the node's own resolvers' configuration.
func (a *Agent) hostResolvConf() string {
	for _, f := range a.resolvConfFiles() {
		if b, err := os.ReadFile(f); err == nil && len(clusterdns.Upstreams(string(b))) > 0 {
			return string(b)
		}
	}
	return ""
}

// resolvConf is a pod's /etc/resolv.conf, by its DNS policy; "" keeps the
// engine's (the node's resolvers).
func (a *Agent) resolvConf(p *corev1.Pod) string {
	policy := p.Spec.DNSPolicy
	if policy == "" {
		policy = corev1.DNSClusterFirst
	}
	if policy == corev1.DNSClusterFirst && p.Spec.HostNetwork {
		policy = corev1.DNSDefault
	}
	var servers, search, options []string
	switch policy {
	case corev1.DNSClusterFirst, corev1.DNSClusterFirstWithHostNet:
		if !a.dnsAddr.IsValid() {
			return ""
		}
		d := a.opts.ClusterDomain
		servers = []string{a.dnsAddr.Addr().String()}
		search = []string{p.Namespace + ".svc." + d, "svc." + d, d}
		options = []string{"ndots:5"}
	case corev1.DNSDefault:
		if p.Spec.DNSConfig == nil {
			return ""
		}
		host := a.hostResolvConf()
		for _, line := range strings.Split(host, "\n") {
			if f := strings.Fields(line); len(f) > 1 && f[0] == "nameserver" {
				servers = append(servers, f[1])
			}
		}
	}
	for _, line := range strings.Split(a.hostResolvConf(), "\n") {
		if policy == corev1.DNSNone {
			break // its DNSConfig alone, as kubelet's
		}
		if f := strings.Fields(line); len(f) > 1 && (f[0] == "search" || f[0] == "domain") {
			for _, d := range f[1:] {
				if d = strings.TrimSuffix(d, "."); d != "" { // systemd-resolved's "search ." is the root
					search = append(search, d)
				}
			}
		}
	}
	if c := p.Spec.DNSConfig; c != nil {
		servers = append(servers, c.Nameservers...)
		search = append(search, c.Searches...)
		for _, o := range c.Options {
			opt := o.Name
			if o.Value != nil {
				opt += ":" + *o.Value
			}
			options = mergeOption(options, opt)
		}
	}
	var b strings.Builder
	for _, s := range dedupe(servers)[:min(3, len(dedupe(servers)))] {
		fmt.Fprintf(&b, "nameserver %s\n", s)
	}
	if s := dedupe(search); len(s) > 0 {
		fmt.Fprintf(&b, "search %s\n", strings.Join(s[:min(maxSearch, len(s))], " "))
	}
	if len(options) > 0 {
		fmt.Fprintf(&b, "options %s\n", strings.Join(options, " "))
	}
	return b.String()
}

// podDomain is the domain of a pod's hostname: with a subdomain,
// SUBDOMAIN.NS.svc.DOMAIN, so that /etc/hosts has its FQDN as kubelet
// writes it; "" without one, or on the node's network.
func podDomain(p *corev1.Pod, clusterDomain string) string {
	if p.Spec.Subdomain == "" || p.Spec.HostNetwork {
		return ""
	}
	if clusterDomain == "" {
		clusterDomain = clusterdns.DefaultDomain
	}
	return p.Spec.Subdomain + "." + p.Namespace + ".svc." + clusterDomain
}

// mergeOption sets an option, replacing one of its name.
func mergeOption(opts []string, opt string) []string {
	name, _, _ := strings.Cut(opt, ":")
	out := slices.DeleteFunc(slices.Clone(opts), func(o string) bool {
		n, _, _ := strings.Cut(o, ":")
		return n == name
	})
	return append(out, opt)
}

func dedupe(s []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range s {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// mountsResolvConf is whether the container mounts its own resolv.conf.
func mountsResolvConf(c *corev1.Container) bool {
	for _, m := range c.VolumeMounts {
		if path.Clean(m.MountPath) == "/etc/resolv.conf" {
			return true
		}
	}
	return false
}

// podDir is where the agent keeps a pod's files.
func (a *Agent) podDir(uid types.UID) string {
	return filepath.Join(a.opts.DataDir, "pods", string(uid))
}

// writeResolvConf writes the pod's resolv.conf, if it gets one, for its
// containers to mount; its path, or "".
func (a *Agent) writeResolvConf(p *corev1.Pod) (string, error) {
	conf := a.resolvConf(p)
	if conf == "" || a.opts.DataDir == "" {
		return "", nil
	}
	dir := a.podDir(p.UID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "resolv.conf")
	if err := os.WriteFile(path, []byte(conf), 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// serviceEnv are the variables kubelet gives a pod's containers for the
// services it sees: those of its namespace (unless enableServiceLinks is
// false) and the API server's, in Docker links' style.
func serviceEnv(p *corev1.Pod, svcs []corev1.Service) []string {
	links := p.Spec.EnableServiceLinks == nil || *p.Spec.EnableServiceLinks
	var out []string
	for _, s := range svcs {
		ip, err := netip.ParseAddr(s.Spec.ClusterIP)
		if err != nil || len(s.Spec.Ports) == 0 {
			continue
		}
		api := s.Namespace == "default" && s.Name == "kubernetes"
		if !api && (!links || s.Namespace != p.Namespace) {
			continue
		}
		name := strings.ToUpper(strings.ReplaceAll(s.Name, "-", "_"))
		first := s.Spec.Ports[0]
		out = append(out, name+"_SERVICE_HOST="+ip.String(), name+"_SERVICE_PORT="+strconv.Itoa(int(first.Port)))
		for _, sp := range s.Spec.Ports {
			if sp.Name != "" {
				out = append(out, name+"_SERVICE_PORT_"+strings.ToUpper(strings.ReplaceAll(sp.Name, "-", "_"))+"="+strconv.Itoa(int(sp.Port)))
			}
		}
		proto := strings.ToLower(string(first.Protocol))
		out = append(out, fmt.Sprintf("%s_PORT=%s://%s:%d", name, proto, ip, first.Port))
		for _, sp := range s.Spec.Ports {
			proto := strings.ToLower(string(sp.Protocol))
			pre := fmt.Sprintf("%s_PORT_%d_%s", name, sp.Port, strings.ToUpper(proto))
			out = append(out, fmt.Sprintf("%s=%s://%s:%d", pre, proto, ip, sp.Port),
				pre+"_PROTO="+proto, fmt.Sprintf("%s_PORT=%d", pre, sp.Port), pre+"_ADDR="+ip.String())
		}
	}
	return out
}
