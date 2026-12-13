// Package egress is the agent-sandbox egress proxy (roadmap 7.2): an HTTP
// forward proxy (plain HTTP and CONNECT) that lets a sandbox reach only
// the hosts on its allow-list. Everything else is denied, and so is every
// private, loopback or link-local address that is not listed explicitly,
// checked on the address actually dialled (no DNS rebinding).
package egress

import (
	"fmt"
	"net/netip"
	"strconv"
	"strings"
)

// Policy is an allow-list. The zero Policy denies everything.
type Policy struct {
	rules []rule
}

type ruleKind int

const (
	kindExact    ruleKind = iota // example.com
	kindWildcard                 // *.example.com: subdomains only
	kindPrefix                   // 10.0.0.0/8 or one address
	kindAny                      // *: every public host
)

type rule struct {
	kind   ruleKind
	host   string       // lower case, no trailing dot; the suffix for wildcards
	prefix netip.Prefix // kindPrefix
	port   int          // 0: any port
	text   string
}

// ParsePolicy reads an allow-list: rules separated by commas or white
// space. A rule is a host name (example.com), a wildcard (*.example.com,
// subdomains only), an address or CIDR (10.0.0.0/8, fd00::1), or * for
// every public host. Host names and addresses may end in :port
// ([v6]:port); without one every port is allowed. An empty spec denies
// everything.
func ParsePolicy(spec string) (Policy, error) {
	var p Policy
	for _, f := range strings.FieldsFunc(spec, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	}) {
		r, err := parseRule(f)
		if err != nil {
			return Policy{}, fmt.Errorf("egress rule %q: %w", f, err)
		}
		p.rules = append(p.rules, r)
	}
	return p, nil
}

func parseRule(s string) (rule, error) {
	if s == "*" {
		return rule{kind: kindAny, text: s}, nil
	}
	if strings.Contains(s, "/") {
		pfx, err := netip.ParsePrefix(s)
		if err != nil {
			return rule{}, fmt.Errorf("bad CIDR: %w", err)
		}
		return rule{kind: kindPrefix, prefix: pfx.Masked(), text: s}, nil
	}
	host, port, err := splitRulePort(s)
	if err != nil {
		return rule{}, err
	}
	if a, err := netip.ParseAddr(host); err == nil {
		if a.Zone() != "" {
			return rule{}, fmt.Errorf("addresses with a zone are not allowed")
		}
		return rule{kind: kindPrefix, prefix: netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen()), port: port, text: s}, nil
	}
	host = normHost(host)
	kind := kindExact
	if suffix, ok := strings.CutPrefix(host, "*."); ok {
		kind, host = kindWildcard, suffix
	}
	if err := checkHostName(host); err != nil {
		return rule{}, err
	}
	return rule{kind: kind, host: host, port: port, text: s}, nil
}

// splitRulePort splits host[:port] and [v6]:port; a bare v6 address has
// no port.
func splitRulePort(s string) (string, int, error) {
	if strings.HasPrefix(s, "[") {
		end := strings.Index(s, "]")
		if end < 0 {
			return "", 0, fmt.Errorf("missing ]")
		}
		host, rest := s[1:end], s[end+1:]
		if rest == "" {
			return host, 0, nil
		}
		port, err := parsePort(strings.TrimPrefix(rest, ":"))
		return host, port, err
	}
	if strings.Count(s, ":") != 1 {
		return s, 0, nil // a name, or a bare v6 address
	}
	host, p, _ := strings.Cut(s, ":")
	port, err := parsePort(p)
	return host, port, err
}

func parsePort(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 65535 {
		return 0, fmt.Errorf("bad port %q", s)
	}
	return n, nil
}

func normHost(h string) string { return strings.TrimSuffix(strings.ToLower(h), ".") }

// checkHostName accepts LDH names: labels of letters, digits and inner
// hyphens, at most 63 characters each.
func checkHostName(h string) error {
	if h == "" || len(h) > 253 {
		return fmt.Errorf("bad host name")
	}
	for _, l := range strings.Split(h, ".") {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return fmt.Errorf("bad host name label %q", l)
		}
		for _, c := range l {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return fmt.Errorf("bad character %q in host name", c)
			}
		}
	}
	return nil
}

// Empty reports whether p denies everything.
func (p Policy) Empty() bool { return len(p.rules) == 0 }

// String is the policy in ParsePolicy's syntax, comma separated.
func (p Policy) String() string {
	out := make([]string, len(p.rules))
	for i, r := range p.rules {
		out[i] = r.text
	}
	return strings.Join(out, ",")
}

// NormalizeHost is host as the policy sees it: brackets, case and a
// trailing dot removed. ok is false for anything that is neither an
// address without a zone nor an LDH host name.
func NormalizeHost(host string) (string, bool) {
	host = normHost(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]"))
	if a, err := netip.ParseAddr(host); err == nil {
		return a.Unmap().String(), a.Zone() == ""
	}
	return host, checkHostName(host) == nil
}

// AllowsHost reports whether a connection to host:port may go ahead, by
// name (or address literal). The address dialled must pass AllowsIP too.
func (p Policy) AllowsHost(host string, port int) bool {
	host, ok := NormalizeHost(host)
	if !ok || port < 1 || port > 65535 {
		return false
	}
	addr, addrErr := netip.ParseAddr(host)
	for _, r := range p.rules {
		if r.port != 0 && r.port != port {
			continue
		}
		switch {
		case r.kind == kindAny:
			return true
		case r.kind == kindPrefix && addrErr == nil && r.prefix.Contains(addr):
			return true
		case r.kind == kindExact && host == r.host:
			return true
		case r.kind == kindWildcard && strings.HasSuffix(host, "."+r.host):
			return true
		}
	}
	return false
}

// AllowsIP reports whether address a may be dialled on port: any public
// unicast address, and a non-public one only when an address rule lists
// it for that port. Zoned, unspecified, multicast and broadcast
// addresses never are.
func (p Policy) AllowsIP(a netip.Addr, port int) bool {
	if !a.IsValid() || a.Zone() != "" {
		return false
	}
	a = a.Unmap()
	if a.IsUnspecified() || a.IsMulticast() || a == netip.AddrFrom4([4]byte{255, 255, 255, 255}) {
		return false
	}
	for _, r := range p.rules {
		if r.kind == kindPrefix && r.prefix.Contains(a) && (r.port == 0 || r.port == port) {
			return true
		}
	}
	return Public(a)
}
