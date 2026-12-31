package agent

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// etcHostsHeader starts the /etc/hosts the agent writes for a pod, as
// kubelet's does: tests tell a managed file from it.
const etcHostsHeader = "# Kubernetes-managed hosts file.\n"

// etcHosts is the pod's /etc/hosts, as kubelet writes it: localhost, the
// pod's own name at its IP (and its FQDN under a subdomain), then the
// pod's hostAliases.
func etcHosts(p *corev1.Pod, podIP, domain string) string {
	var b strings.Builder
	b.WriteString(etcHostsHeader)
	b.WriteString("127.0.0.1\tlocalhost\n::1\tlocalhost ip6-localhost ip6-loopback\n" +
		"fe00::0\tip6-localnet\nfe00::0\tip6-mcastprefix\nfe00::1\tip6-allnodes\nfe00::2\tip6-allrouters\n")
	if podIP != "" {
		name := hostname(p)
		if p.Spec.Subdomain != "" {
			fmt.Fprintf(&b, "%s\t%s.%s.%s.svc.%s\t%s\n", podIP, name, p.Spec.Subdomain, p.Namespace, domain, name)
		} else {
			fmt.Fprintf(&b, "%s\t%s\n", podIP, name)
		}
	}
	b.WriteString(hostAliases(p.Spec.HostAliases))
	return b.String()
}

// hostAliases are the pod's extra /etc/hosts entries, one line per IP.
func hostAliases(aliases []corev1.HostAlias) string {
	if len(aliases) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n# Entries added by HostAliases.\n")
	for _, a := range aliases {
		fmt.Fprintf(&b, "%s\t%s\n", a.IP, strings.Join(a.Hostnames, "\t"))
	}
	return b.String()
}

// managesEtcHosts is whether the agent gives c its /etc/hosts: not on
// the node's network, nor where c mounts one of its own.
func managesEtcHosts(p *corev1.Pod, c *corev1.Container) bool {
	if p.Spec.HostNetwork {
		return false
	}
	for _, m := range c.VolumeMounts {
		if path.Clean(m.MountPath) == "/etc/hosts" {
			return false
		}
	}
	return true
}

// writeEtcHosts writes the pod's /etc/hosts for its containers to mount;
// its path, or "" (no data directory).
func (a *Agent) writeEtcHosts(p *corev1.Pod, podIP string) (string, error) {
	if a.opts.DataDir == "" {
		return "", nil
	}
	dir := a.podDir(p.UID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	file := filepath.Join(dir, "etc-hosts")
	if err := os.WriteFile(file, []byte(etcHosts(p, podIP, a.opts.ClusterDomain)), 0o644); err != nil {
		return "", err
	}
	return file, nil
}
