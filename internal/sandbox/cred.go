package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/moby/moby/api/types/mount"
)

const (
	// OptEgressCreds lists the network's credential hosts
	// (engine/networks.OptEgressCreds); the values go separately.
	OptEgressCreds = "sax.egress.creds"
	// caCertPath and caBundlePath are where the sandbox finds its CA:
	// alone, and after the engine host's roots.
	caCertPath   = "/etc/sax/sandbox/ca.pem"
	caBundlePath = "/etc/sax/sandbox/bundle.pem"
	credTimeout  = 30 * time.Second
)

// Cred is a credential the engine's proxy adds to the sandbox's requests
// to Host:Port; the sandbox never sees Value.
type Cred struct {
	Host   string
	Port   int
	Header string
	Value  string
}

// CAFiles are the sandbox network's CA, as the engine wrote it (paths on
// the engine's host).
type CAFiles struct {
	CACert     string
	CAFile     string
	BundleFile string
}

// CredentialSetter hands a sandbox network's credentials to the engine.
type CredentialSetter interface {
	SetNetworkCredentials(ctx context.Context, network string, creds []Cred) (CAFiles, error)
}

var (
	hostRE   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$`)
	headerRE = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")
	schemeRE = regexp.MustCompile(`^[A-Za-z0-9._~+/-]*$`)
)

// ParseCred reads a --cred rule: HOST[:PORT]=SOURCE[,header=NAME][,scheme=WORD].
// SOURCE is env:NAME or file:PATH, read here (never a literal, which would
// sit in shell history). The header defaults to Authorization, with the
// scheme Bearer; another header defaults to no scheme; scheme= sends the
// value as it is.
func ParseCred(spec string, getenv func(string) (string, bool), readFile func(string) ([]byte, error)) (Cred, error) {
	target, rest, ok := strings.Cut(spec, "=")
	if !ok || target == "" {
		return Cred{}, fmt.Errorf("--cred %q: want HOST[:PORT]=env:NAME or HOST[:PORT]=file:PATH", spec)
	}
	host, port, err := parseTarget(target)
	if err != nil {
		return Cred{}, err
	}
	fields := strings.Split(rest, ",")
	c := Cred{Host: host, Port: port, Header: "Authorization"}
	scheme, schemeSet := "", false
	for _, f := range fields[1:] {
		k, v, _ := strings.Cut(f, "=")
		switch strings.TrimSpace(k) {
		case "header":
			c.Header = strings.TrimSpace(v)
		case "scheme":
			scheme, schemeSet = strings.TrimSpace(v), true
		default:
			return Cred{}, fmt.Errorf("--cred for %s: unknown option %q (header=, scheme=)", target, k)
		}
	}
	if !headerRE.MatchString(c.Header) {
		return Cred{}, fmt.Errorf("--cred for %s: %q is not a header name", target, c.Header)
	}
	if !schemeRE.MatchString(scheme) {
		return Cred{}, fmt.Errorf("--cred for %s: %q is not a scheme", target, scheme)
	}
	if !schemeSet && strings.EqualFold(c.Header, "Authorization") {
		scheme = "Bearer"
	}
	secret, err := readSecret(target, fields[0], getenv, readFile)
	if err != nil {
		return Cred{}, err
	}
	c.Value = secret
	if scheme != "" {
		c.Value = scheme + " " + secret
	}
	return c, nil
}

func parseTarget(target string) (string, int, error) {
	host, port := target, 443
	if h, p, err := net.SplitHostPort(target); err == nil {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return "", 0, fmt.Errorf("--cred %s: bad port", target)
		}
		host, port = h, n
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if ip := net.ParseIP(host); ip != nil {
		return ip.String(), port, nil
	}
	if !hostRE.MatchString(host) {
		return "", 0, fmt.Errorf("--cred %s: not a host name or address", target)
	}
	return host, port, nil
}

// readSecret reads source; errors name the variable or file, not a value.
func readSecret(target, source string, getenv func(string) (string, bool), readFile func(string) ([]byte, error)) (string, error) {
	kind, name, _ := strings.Cut(source, ":")
	var v string
	switch kind {
	case "env":
		s, ok := getenv(name)
		if !ok || name == "" {
			return "", fmt.Errorf("--cred for %s: $%s is not set", target, name)
		}
		v = s
	case "file":
		b, err := readFile(name)
		if err != nil {
			return "", fmt.Errorf("--cred for %s: read %s: %w", target, name, err)
		}
		v = strings.TrimRight(string(b), "\r\n")
	default:
		return "", fmt.Errorf("--cred for %s: the source must be env:NAME or file:PATH", target)
	}
	if v == "" {
		return "", fmt.Errorf("--cred for %s: %s is empty", target, source)
	}
	return v, nil
}

// credTargets is the network option: each credential's host:port.
func credTargets(creds []Cred) string {
	out := make([]string, 0, len(creds))
	for _, c := range creds {
		out = append(out, net.JoinHostPort(c.Host, strconv.Itoa(c.Port)))
	}
	return strings.Join(out, ",")
}

// caEnv points tools at the sandbox's CA: the bundle where the setting
// replaces a tool's roots, the CA alone where it adds to them.
func caEnv() []string {
	return []string{
		"SSL_CERT_FILE=" + caBundlePath, "REQUESTS_CA_BUNDLE=" + caBundlePath, "CURL_CA_BUNDLE=" + caBundlePath,
		"GIT_SSL_CAINFO=" + caBundlePath, "PIP_CERT=" + caBundlePath, "NODE_EXTRA_CA_CERTS=" + caCertPath,
	}
}

func caMounts(f CAFiles) []mount.Mount {
	return []mount.Mount{
		{Type: mount.TypeBind, Source: f.CAFile, Target: caCertPath, ReadOnly: true},
		{Type: mount.TypeBind, Source: f.BundleFile, Target: caBundlePath, ReadOnly: true},
	}
}

// setCredentials hands creds to the engine: through e's own method if it
// has one, else over its connection (sax's PUT /sax/networks/.../credentials).
func setCredentials(ctx context.Context, e Engine, network string, creds []Cred) (CAFiles, error) {
	if cs, ok := e.(CredentialSetter); ok {
		return cs.SetNetworkCredentials(ctx, network, creds)
	}
	d, ok := e.(interface {
		Dialer() func(context.Context) (net.Conn, error)
	})
	if !ok {
		return CAFiles{}, errors.New("--cred needs a sax engine")
	}
	return putCredentials(ctx, d.Dialer(), network, creds)
}

// putCredentials is PUT /sax/networks/{network}/credentials over dial.
func putCredentials(ctx context.Context, dial func(context.Context) (net.Conn, error), network string, creds []Cred) (CAFiles, error) {
	body, err := json.Marshal(struct{ Credentials []Cred }{creds})
	if err != nil {
		return CAFiles{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, credTimeout)
	defer cancel()
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx) }}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut,
		"http://engine/sax/networks/"+url.PathEscape(network)+"/credentials", bytes.NewReader(body))
	if err != nil {
		return CAFiles{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		return CAFiles{}, fmt.Errorf("set the sandbox's credentials: %w", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return CAFiles{}, errors.New("this engine has no credential proxy (--cred): update sax and restart the engine")
	case resp.StatusCode != http.StatusOK:
		var m struct{ Message string }
		_ = json.Unmarshal(b, &m)
		return CAFiles{}, fmt.Errorf("set the sandbox's credentials: %s", strings.TrimSpace(m.Message))
	}
	var f CAFiles
	if err := json.Unmarshal(b, &f); err != nil || f.CAFile == "" || f.BundleFile == "" {
		return CAFiles{}, errors.New("set the sandbox's credentials: the engine's answer has no CA files")
	}
	return f, nil
}
