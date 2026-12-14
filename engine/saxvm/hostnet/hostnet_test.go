//go:build linux

package hostnet

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netns"
	"golang.org/x/sys/unix"
)

// newNetns makes a named netns with a veth (eth0, 10.88.0.5/16, default via
// 10.88.0.1) and returns its path.
func newNetns(t *testing.T) string {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("needs root (network namespaces)")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	orig, err := netns.Get()
	if err != nil {
		t.Fatal(err)
	}
	defer orig.Close()
	name := "saxvmtest" + filepath.Base(t.TempDir())
	ns, err := netns.NewNamed(name)
	if err != nil {
		t.Skipf("netns: %v", err)
	}
	t.Cleanup(func() { _ = netns.DeleteNamed(name) })
	defer func() { _ = netns.Set(orig) }()
	veth := &netlink.Veth{LinkAttrs: netlink.LinkAttrs{Name: "eth0", MTU: 1450}, PeerName: "peer0"}
	if err := netlink.LinkAdd(veth); err != nil {
		t.Fatal(err)
	}
	eth0, _ := netlink.LinkByName("eth0")
	addr, _ := netlink.ParseAddr("10.88.0.5/16")
	if err := netlink.AddrAdd(eth0, addr); err != nil {
		t.Fatal(err)
	}
	_ = netlink.LinkSetUp(eth0)
	peer, _ := netlink.LinkByName("peer0")
	_ = netlink.LinkSetUp(peer)
	if err := netlink.RouteAdd(&netlink.Route{LinkIndex: eth0.Attrs().Index, Gw: net.ParseIP("10.88.0.1")}); err != nil {
		t.Fatal(err)
	}
	ns.Close()
	return "/run/netns/" + name
}

func TestSetup(t *testing.T) {
	path := newNetns(t)
	nics, err := Setup(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		for _, n := range nics {
			n.Tap.Close()
		}
	}()
	// both ends of the veth pair live in the namespace here
	var eth0 *NIC
	for i := range nics {
		if nics[i].Link.Name == "eth0" {
			eth0 = &nics[i]
		}
	}
	if len(nics) != 2 || eth0 == nil {
		t.Fatalf("nics %+v", nics)
	}
	l := eth0.Link
	if l.MTU != 1450 || len(l.Addrs) != 1 || l.Addrs[0] != "10.88.0.5/16" || l.MAC == "" {
		t.Fatalf("link %+v", l)
	}
	if len(l.Routes) != 1 || l.Routes[0].Dst != "" || l.Routes[0].Gw != "10.88.0.1" {
		t.Fatalf("routes %+v", l.Routes)
	}
	ns, err := netns.GetFromPath(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ns.Close()
	h, err := netlink.NewHandleAt(ns)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	link, err := h.LinkByName("eth0")
	if err != nil {
		t.Fatal(err)
	}
	filters, err := h.FilterList(link, netlink.MakeHandle(0xffff, 0))
	if err != nil || len(filters) != 1 {
		t.Fatalf("filters on eth0: %v %v", filters, err)
	}
	if _, err := h.LinkByName(tapPrefix + "1"); err != nil {
		if _, err := h.LinkByName(tapPrefix + "2"); err != nil {
			t.Fatalf("no tap: %v", err)
		}
	}
}

func TestSetupNoNetwork(t *testing.T) {
	nics, err := Setup("")
	if err != nil || nics != nil {
		t.Fatalf("%v %v", nics, err)
	}
	if _, err := Setup("/nonexistent/netns"); err == nil {
		t.Fatal("missing netns accepted")
	}
}

func TestWireable(t *testing.T) {
	mac, _ := net.ParseMAC("02:42:ac:11:00:02")
	cases := []struct {
		name string
		l    netlink.Link
		want bool
	}{
		{"veth", &netlink.Veth{LinkAttrs: netlink.LinkAttrs{HardwareAddr: mac, EncapType: "ether"}}, true},
		{"loopback", &netlink.Device{LinkAttrs: netlink.LinkAttrs{Flags: unix.IFF_LOOPBACK, EncapType: "loopback"}}, false},
		{"tap", &netlink.Tuntap{LinkAttrs: netlink.LinkAttrs{HardwareAddr: mac, EncapType: "ether"}}, false},
		{"ipip tunnel", &netlink.Iptun{LinkAttrs: netlink.LinkAttrs{HardwareAddr: net.HardwareAddr{0, 0, 0, 0}, EncapType: "ipip"}}, false},
		{"sit, no MAC", &netlink.Sittun{LinkAttrs: netlink.LinkAttrs{EncapType: "sit"}}, false},
	}
	for _, c := range cases {
		if got := wireable(c.l); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

func TestIsDefault(t *testing.T) {
	if !isDefault("0.0.0.0/0") || isDefault("10.0.0.0/8") {
		t.Fatal("isDefault")
	}
	_ = unix.ETH_P_ALL
}
