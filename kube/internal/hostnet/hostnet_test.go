package hostnet

import (
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/asc/sax/kube/internal/agent"
)

func prefixes(s ...string) []netip.Prefix {
	var out []netip.Prefix
	for _, p := range s {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}

func TestLoadKey(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "agent")
	k, err := loadKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(dir, keyFile))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("key file %v %v", st, err)
	}
	again, err := loadKey(dir)
	if err != nil || again != k {
		t.Fatalf("the key changed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, keyFile), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadKey(dir); err == nil || !strings.Contains(err.Error(), keyFile) {
		t.Fatalf("bad key: %v", err)
	}
}

func TestRules(t *testing.T) {
	got := masqRules(prefixes("10.244.0.0/24", "10.244.1.0/24"))
	want := [][]string{{"-d", "10.244.0.0/24", "-j", "RETURN"}, {"-d", "10.244.1.0/24", "-j", "RETURN"}, {"-j", "MASQUERADE"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("masq %v", got)
	}
	if f := fwdRules("wg", "br"); len(f) != 4 || f[0][1] != "wg" || f[3][1] != "br" {
		t.Errorf("forward %v", f)
	}
	j := jumps(netip.MustParsePrefix("10.244.0.0/24"))
	if j[0].table != "nat" || j[0].chain != "POSTROUTING" || j[0].args[1] != "10.244.0.0/24" || j[0].args[len(j[0].args)-1] != masqChain ||
		j[1].table != "filter" || j[1].args[len(j[1].args)-1] != fwdChain {
		t.Errorf("jumps %v", j)
	}
}

func TestChains(t *testing.T) {
	save := "# Generated\n*nat\n:PREROUTING ACCEPT [0:0]\n:SAXK-SVC-AB - [0:0]\n-A PREROUTING -j SAXK-SERVICES\nCOMMIT\n"
	if got := chains(save); !reflect.DeepEqual(got, []string{"PREROUTING", "SAXK-SVC-AB"}) {
		t.Errorf("chains %v", got)
	}
}

func TestRoutes(t *testing.T) {
	plan := agent.NetPlan{Peers: []agent.Peer{{PodCIDR: netip.MustParsePrefix("10.244.1.0/24")}, {PodCIDR: netip.MustParsePrefix("10.244.2.0/24")}}}
	want := peerCIDRs(plan)
	if !reflect.DeepEqual(want, prefixes("10.244.1.0/24", "10.244.2.0/24")) {
		t.Fatalf("peer CIDRs %v", want)
	}
	if got := staleRoutes(prefixes("10.244.1.0/24", "10.244.7.0/24"), want); !reflect.DeepEqual(got, prefixes("10.244.7.0/24")) {
		t.Errorf("stale %v", got)
	}
	if a := tunnelAddr(netip.MustParsePrefix("10.244.3.7/24")); a.String() != "10.244.3.0" {
		t.Errorf("tunnel address %s", a)
	}
	c := Config{}
	c.defaults()
	if c.Device != agent.TunnelDevice || c.Port != agent.DefaultTunnelPort || c.MTU != agent.DefaultTunnelMTU || c.Logf == nil || c.WireGuard != WireGuardAuto {
		t.Errorf("defaults %+v", c)
	}
	for _, v := range []string{"", "auto", "kernel", "userspace"} {
		if err := CheckWireGuard(v); err != nil {
			t.Errorf("%q: %v", v, err)
		}
	}
	if err := CheckWireGuard("tun"); err == nil {
		t.Error("took tun")
	}
}

func TestStalePeers(t *testing.T) {
	k := func(b byte) wgtypes.Key { var k wgtypes.Key; k[0] = b; return k }
	got := stalePeers([]wgtypes.Key{k(1), k(2), k(3)}, []wgtypes.PeerConfig{{PublicKey: k(2)}, {PublicKey: k(4)}})
	if len(got) != 2 || got[0].PublicKey != k(1) || got[1].PublicKey != k(3) || !got[0].Remove || !got[1].Remove {
		t.Fatalf("stale %+v", got)
	}
	if got := stalePeers(nil, nil); got != nil {
		t.Fatalf("none: %v", got)
	}
}
