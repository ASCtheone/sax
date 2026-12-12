package egress

import (
	"net/netip"
	"testing"
)

func TestZonedAddressesNeverPass(t *testing.T) {
	p, err := ParsePolicy("*")
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"::1%lo", "[::1%25lo]", "fe80::1%eth0", "[fe80::1%eth0]"} {
		if p.AllowsHost(h, 22) {
			t.Errorf("AllowsHost(%q) = true", h)
		}
	}
	for _, a := range []string{"::1%lo", "fe80::1%eth0", "2606:4700::1%eth0"} {
		if p.AllowsIP(netip.MustParseAddr(a), 22) || Public(netip.MustParseAddr(a)) {
			t.Errorf("AllowsIP(%s) = true", a)
		}
	}
	if _, err := ParsePolicy("fe80::1%eth0"); err == nil {
		t.Fatal("a rule with a zone must be refused")
	}
}

func TestAddressRulePortAppliesByName(t *testing.T) {
	p, err := ParsePolicy("*, 192.168.1.10:5432")
	if err != nil {
		t.Fatal(err)
	}
	a := netip.MustParseAddr("192.168.1.10")
	if !p.AllowsIP(a, 5432) || p.AllowsIP(a, 22) {
		t.Fatal("an address rule's port must hold when the address is reached by name")
	}
}

func TestNonLDHHostsRefused(t *testing.T) {
	p, err := ParsePolicy("*")
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"exämple.com", "a b.com", "under_score.com", "", "-x.com"} {
		if p.AllowsHost(h, 443) {
			t.Errorf("AllowsHost(%q) = true", h)
		}
	}
	if h, ok := NormalizeHost("[Example.COM.]"); !ok || h != "example.com" {
		t.Fatalf("NormalizeHost = %q %v", h, ok)
	}
	if h, ok := NormalizeHost("::ffff:1.2.3.4"); !ok || h != "1.2.3.4" {
		t.Fatalf("NormalizeHost v4-mapped = %q %v", h, ok)
	}
}

func TestMoreNonPublicRanges(t *testing.T) {
	for _, a := range []string{"::a00:1", "::7f00:1", "100::1", "64:ff9b:1::a00:1", "2002:a00:1::1", "2002:5db8:d70e::1"} {
		if Public(netip.MustParseAddr(a)) {
			t.Errorf("Public(%s) = true", a)
		}
	}
	if !Public(netip.MustParseAddr("2606:4700::1111")) {
		t.Fatal("a global v6 address is public")
	}
}
