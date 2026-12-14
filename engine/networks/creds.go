package networks

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/asc/sax/engine/egress"
	"github.com/asc/sax/engine/errs"
)

// OptEgressCreds lists a sandbox network's credential targets (host or
// host:port, default port 443): hosts the proxy ends TLS for, to add a
// credential the sandbox never sees. The values come separately, through
// SetCredentials, and are kept in memory only.
const OptEgressCreds = "sax.egress.creds"

// systemRootFiles are where Linux distributions keep their CA bundle
// (crypto/x509's list).
var systemRootFiles = []string{
	"/etc/ssl/certs/ca-certificates.crt",
	"/etc/pki/tls/certs/ca-bundle.crt",
	"/etc/ssl/ca-bundle.pem",
	"/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem",
	"/etc/ssl/cert.pem",
}

// CAFiles are a sandbox network's CA certificate (PEM) and where the
// engine wrote it: alone, and after the host's own roots (a bundle for
// tools whose CA setting replaces their roots).
type CAFiles struct {
	CACert     string
	CAFile     string
	BundleFile string
}

// parseCredTargets reads OptEgressCreds into sorted host:port targets.
func parseCredTargets(spec string) ([]string, error) {
	var out []string
	for _, f := range strings.Split(spec, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		host, port := f, "443"
		if h, p, err := net.SplitHostPort(f); err == nil {
			host, port = h, p
		}
		n, err := strconv.Atoi(port)
		norm, ok := egress.NormalizeHost(host)
		if err != nil || !ok || norm == "" || n < 1 || n > 65535 {
			return nil, fmt.Errorf("%s: %q is not host or host:port", OptEgressCreds, f)
		}
		t := net.JoinHostPort(norm, strconv.Itoa(n))
		if !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	if len(out) > egress.MaxCredentials {
		return nil, fmt.Errorf("%s: %d targets, at most %d", OptEgressCreds, len(out), egress.MaxCredentials)
	}
	slices.Sort(out)
	return out, nil
}

// checkCreds validates a create request's credential targets.
func checkCreds(options map[string]string) error {
	spec, ok := options[OptEgressCreds]
	if !ok {
		return nil
	}
	if _, ok := options[OptEgressAllow]; !ok {
		return errs.Invalid(OptEgressCreds + " needs a sandbox network (" + OptEgressAllow + ")")
	}
	if _, err := parseCredTargets(spec); err != nil {
		return errs.Invalid(err.Error())
	}
	return nil
}

// credTargetsOf is n's credential targets (none if invalid).
func credTargetsOf(n Network) []string {
	t, _ := parseCredTargets(n.Options[OptEgressCreds])
	return t
}

// SetCredentials gives the proxy of sandbox network ref the values for
// its credential targets: one for each, no others. They stay in memory
// (an engine restart drops them, and the hosts are then refused). The
// network's CA is made on the first call and kept, so its files stay put.
func (m *Manager) SetCredentials(ref string, creds []egress.Credential) (CAFiles, error) {
	n, err := m.store.Get(ref)
	if err != nil {
		return CAFiles{}, err
	}
	// as an attach: Remove can't run meanwhile, so nothing is left behind
	// for a network that went
	l := m.lock(n.ID)
	l.RLock()
	defer l.RUnlock()
	if n, err = m.store.Get(n.ID); err != nil {
		return CAFiles{}, err
	}
	targets := credTargetsOf(n)
	if len(targets) == 0 {
		return CAFiles{}, errs.Invalid(fmt.Sprintf("network %s has no credential hosts (%s)", n.Name, OptEgressCreds))
	}
	var hosts []string
	for _, t := range targets {
		h, _, _ := net.SplitHostPort(t)
		hosts = append(hosts, h)
	}
	if err := egress.CheckCredentials(creds); err != nil {
		return CAFiles{}, errs.Invalid(err.Error())
	}
	if err := sameTargets(creds, targets); err != nil {
		return CAFiles{}, errs.Invalid(fmt.Sprintf("network %s: %v", n.Name, err))
	}
	ca, err := m.egr.caFor(n.ID, slices.Compact(hosts))
	if err != nil {
		return CAFiles{}, err
	}
	c, err := egress.NewCredentials(ca, creds)
	if err != nil {
		return CAFiles{}, errs.Invalid(err.Error())
	}
	files, err := m.egr.writeCA(n.ID, ca)
	if err != nil {
		return CAFiles{}, fmt.Errorf("network %s: %w", n.Name, err)
	}
	m.egr.setCreds(n.ID, c)
	return files, nil
}

// sameTargets checks creds cover exactly targets.
func sameTargets(creds []egress.Credential, targets []string) error {
	got := make([]string, 0, len(creds))
	for _, r := range creds {
		h, _ := egress.NormalizeHost(r.Host)
		got = append(got, net.JoinHostPort(h, strconv.Itoa(r.Port)))
	}
	slices.Sort(got)
	for _, t := range targets {
		if !slices.Contains(got, t) {
			return fmt.Errorf("no credential for %s", t)
		}
	}
	for _, g := range got {
		if !slices.Contains(targets, g) {
			return fmt.Errorf("%s is not a credential host of the network (%s)", g, OptEgressCreds)
		}
	}
	return nil
}

// readFirst is the first of files that can be read.
func readFirst(files []string) []byte {
	for _, f := range files {
		if b, err := os.ReadFile(f); err == nil && len(b) > 0 {
			return b
		}
	}
	return nil
}

// caFor is netID's CA, made for hosts on first use.
func (e *egressServers) caFor(netID string, hosts []string) (*egress.CA, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if ca, ok := e.cas[netID]; ok {
		return ca, nil
	}
	ca, err := egress.NewCA("sax sandbox "+netID[:min(12, len(netID))], hosts...)
	if err != nil {
		return nil, err
	}
	e.cas[netID] = ca
	return ca, nil
}

// writeCA writes ca's certificate, alone and as a bundle after the host's
// roots, under the network's directory.
func (e *egressServers) writeCA(netID string, ca *egress.CA) (CAFiles, error) {
	dir := filepath.Join(e.caDir, netID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return CAFiles{}, fmt.Errorf("CA directory: %w", err)
	}
	files := CAFiles{CACert: string(ca.PEM()), CAFile: filepath.Join(dir, "ca.pem"), BundleFile: filepath.Join(dir, "bundle.pem")}
	roots := e.systemRoots()
	if len(roots) == 0 && e.logf != nil {
		e.logf("network %s: no system CA bundle found: the sandbox's bundle holds only its own CA", netID)
	}
	bundle := append(slices.Clone(roots), '\n')
	bundle = append(bundle, ca.PEM()...)
	for path, b := range map[string][]byte{files.CAFile: ca.PEM(), files.BundleFile: bundle} {
		if err := os.WriteFile(path, b, 0o644); err != nil {
			return CAFiles{}, fmt.Errorf("write %s: %w", path, err)
		}
	}
	return files, nil
}

// setCreds stores c for netID and hands it to the running proxy.
func (e *egressServers) setCreds(netID string, c *egress.Credentials) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.creds[netID] = c
	if s, ok := e.servers[netID]; ok {
		s.proxy.SetCredentials(c)
	}
}

// credsFor is what a new proxy for n starts with: its credentials, or,
// when the engine lost them, its targets withheld. Callers hold e.mu.
func (e *egressServers) credsFor(n Network) (*egress.Credentials, error) {
	if c, ok := e.creds[n.ID]; ok {
		return c, nil
	}
	targets := credTargetsOf(n)
	if len(targets) == 0 {
		return nil, nil
	}
	return egress.Withheld(targets)
}

// forget drops netID's credentials, CA and files (the network goes).
func (e *egressServers) forget(netID string) {
	e.mu.Lock()
	delete(e.creds, netID)
	delete(e.cas, netID)
	l := e.logs[netID]
	delete(e.logs, netID)
	e.mu.Unlock()
	if l != nil {
		l.close()
	}
	if e.caDir != "" {
		_ = os.RemoveAll(filepath.Join(e.caDir, netID))
	}
}
