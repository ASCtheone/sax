package egress

import (
	"net/netip"
	"strings"
	"testing"
)

func TestParsePolicyErrors(t *testing.T) {
	bad := []string{
		"exa$mple.com",
		"*.",               // wildcard with no domain
		"*example.com",     // wildcard not followed by a dot
		"a.*.com",          // wildcard in the middle
		"example.com:0",    // port 0
		"example.com:http", // named port
		"example.com:70000",
		"10.0.0.0/33",
		"10.0.0.0/8:443", // a port on a CIDR
		"-bad.com",
		"bad-.com",
		"under_score.com",
		"http://example.com",
		strings.Repeat("a", 64) + ".com", // label too long
	}
	for _, s := range bad {
		if _, err := ParsePolicy(s); err == nil {
			t.Errorf("ParsePolicy(%q) = nil error", s)
		}
	}
}

func TestParsePolicyEmptyDeniesAll(t *testing.T) {
	for _, spec := range []string{"", " ", ",, ,"} {
		p, err := ParsePolicy(spec)
		if err != nil {
			t.Fatal(err)
		}
		if !p.Empty() || p.AllowsHost("example.com", 443) {
			t.Fatalf("%q must deny all", spec)
		}
	}
}

func TestAllowsHost(t *testing.T) {
	p, err := ParsePolicy("Example.COM, *.npmjs.org api.github.com:443\n10.1.2.0/24,192.168.9.9 [fd00::1]:8443 fd00:1::/64")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		host string
		port int
		want bool
	}{
		{"example.com", 80, true},
		{"EXAMPLE.com.", 443, true},
		{"www.example.com", 443, false}, // exact rules don't cover subdomains
		{"registry.npmjs.org", 443, true},
		{"a.b.npmjs.org", 443, true},
		{"npmjs.org", 443, false}, // *.x covers subdomains only
		{"evilnpmjs.org", 443, false},
		{"api.github.com", 443, true},
		{"api.github.com", 80, false},
		{"github.com", 443, false},
		{"10.1.2.3", 22, true},
		{"10.1.3.3", 22, false},
		{"192.168.9.9", 1, true},
		{"fd00::1", 8443, true},
		{"fd00::1", 443, false},
		{"fd00:1::5", 443, true},
		{"", 443, false},
		{"example.com", 0, false},
	}
	for _, tt := range tests {
		if got := p.AllowsHost(tt.host, tt.port); got != tt.want {
			t.Errorf("AllowsHost(%q, %d) = %v, want %v", tt.host, tt.port, got, tt.want)
		}
	}
}

func TestAllowAllStar(t *testing.T) {
	p, err := ParsePolicy("*")
	if err != nil {
		t.Fatal(err)
	}
	if !p.AllowsHost("anything.example", 443) || !p.AllowsHost("8.8.8.8", 53) {
		t.Fatal("* must allow every host")
	}
	// * still keeps private addresses out
	if p.AllowsIP(netip.MustParseAddr("10.0.0.1"), 443) || !p.AllowsIP(netip.MustParseAddr("8.8.8.8"), 443) {
		t.Fatal("* must not open private addresses")
	}
}

func TestAllowsIP(t *testing.T) {
	p, err := ParsePolicy("example.com, 10.1.2.0/24, 127.0.0.1, 169.254.169.254")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		ip   string
		want bool
	}{
		{"93.184.215.14", true},
		{"2606:2800:21f:cb07:6820:80da:af6b:16d8", true},
		{"10.1.2.3", true},  // listed CIDR
		{"10.1.3.3", false}, // private
		{"172.16.0.1", false},
		{"192.168.1.1", false},
		{"100.64.0.1", false}, // CGNAT
		{"127.0.0.1", true},   // listed
		{"127.0.0.2", false},  // loopback
		{"169.254.169.254", true},
		{"169.254.1.1", false}, // link-local (cloud metadata lives here)
		{"0.0.0.0", false},
		{"224.0.0.1", false},
		{"255.255.255.255", false},
		{"::1", false},
		{"fe80::1", false},
		{"fd00::1", false},
		{"::ffff:10.0.0.1", false}, // v4-mapped private
		{"::ffff:93.184.215.14", true},
		{"64:ff9b::a00:1", false}, // NAT64 of a private address
		{"64:ff9b::5db8:d70e", true},
	}
	for _, tt := range tests {
		if got := p.AllowsIP(netip.MustParseAddr(tt.ip), 443); got != tt.want {
			t.Errorf("AllowsIP(%s) = %v, want %v", tt.ip, got, tt.want)
		}
	}
	if p.AllowsIP(netip.Addr{}, 443) {
		t.Fatal("invalid address allowed")
	}
}

func TestPolicyString(t *testing.T) {
	p, err := ParsePolicy("b.com *.a.com:443 10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	if got := p.String(); got != "b.com,*.a.com:443,10.0.0.0/8" {
		t.Fatalf("String() = %q", got)
	}
}
