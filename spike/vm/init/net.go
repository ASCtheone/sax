//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/insomniacslk/dhcp/dhcpv4/nclient4"
	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

const dhcpTimeout = 10 * time.Second

// setClock sets the guest clock from sax.time=<unix seconds> on the cmdline,
// so TLS (registry pulls) works even without a trustworthy RTC.
func setClock() error {
	v := cmdlineValue("sax.time")
	if v == "" {
		return nil
	}
	sec, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return fmt.Errorf("bad sax.time %q: %w", v, err)
	}
	tv := unix.Timeval{Sec: sec}
	if err := unix.Settimeofday(&tv); err != nil {
		return fmt.Errorf("settimeofday: %w", err)
	}
	return nil
}

// setupNetwork configures the first ethernet link over DHCP when sax.net=1.
func setupNetwork() error {
	if cmdlineValue("sax.net") != "1" {
		return nil
	}
	link, err := firstEthernet()
	if err != nil {
		return err
	}
	if err := netlink.LinkSetUp(link); err != nil {
		return fmt.Errorf("link %s up: %w", link.Attrs().Name, err)
	}
	start := time.Now()
	lease, err := dhcpLease(link.Attrs().Name)
	if err != nil {
		return err
	}
	if err := applyLease(link, lease); err != nil {
		return err
	}
	logf("network %s: %s gw %s dns %v (dhcp %v)", link.Attrs().Name, lease.addr, lease.gateway,
		lease.dns, time.Since(start).Round(time.Millisecond))
	return nil
}

func firstEthernet() (netlink.Link, error) {
	links, err := netlink.LinkList()
	if err != nil {
		return nil, fmt.Errorf("list links: %w", err)
	}
	for _, l := range links {
		if l.Type() == "device" && l.Attrs().Flags&net.FlagLoopback == 0 {
			return l, nil
		}
	}
	return nil, errors.New("no ethernet device (start saxvm with -net)")
}

type lease struct {
	addr    *net.IPNet
	gateway net.IP
	dns     []net.IP
}

func dhcpLease(ifname string) (lease, error) {
	client, err := nclient4.New(ifname)
	if err != nil {
		return lease{}, fmt.Errorf("dhcp client: %w", err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), dhcpTimeout)
	defer cancel()
	l, err := client.Request(ctx)
	if err != nil {
		return lease{}, fmt.Errorf("dhcp request: %w", err)
	}
	ack := l.ACK
	mask := ack.SubnetMask()
	if mask == nil {
		mask = net.CIDRMask(24, 32)
	}
	out := lease{addr: &net.IPNet{IP: ack.YourIPAddr, Mask: mask}, dns: ack.DNS()}
	if r := ack.Router(); len(r) > 0 {
		out.gateway = r[0]
	}
	return out, nil
}

func applyLease(link netlink.Link, l lease) error {
	if err := netlink.AddrAdd(link, &netlink.Addr{IPNet: l.addr}); err != nil {
		return fmt.Errorf("add address %s: %w", l.addr, err)
	}
	if l.gateway != nil {
		route := &netlink.Route{LinkIndex: link.Attrs().Index, Gw: l.gateway}
		if err := netlink.RouteAdd(route); err != nil {
			return fmt.Errorf("add default route via %s: %w", l.gateway, err)
		}
	}
	return writeResolvConf(l.dns, l.gateway)
}

func writeResolvConf(dns []net.IP, fallback net.IP) error {
	if len(dns) == 0 && fallback != nil {
		dns = []net.IP{fallback}
	}
	var b strings.Builder
	for _, ip := range dns {
		fmt.Fprintf(&b, "nameserver %s\n", ip)
	}
	if err := os.MkdirAll("/etc", 0o755); err != nil {
		return err
	}
	return os.WriteFile("/etc/resolv.conf", []byte(b.String()), 0o644)
}

// writeEtc creates the minimal files tools expect to find.
var keepExisting = map[string]bool{"/etc/passwd": true, "/etc/group": true}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func writeEtc() error {
	files := map[string]string{
		"/etc/hosts":    "127.0.0.1 localhost saxvm\n::1 localhost\n",
		"/etc/passwd":   "root:x:0:0:root:/root:/bin/ss\n",
		"/etc/group":    "root:x:0:\ndocker:x:999:\n",
		"/etc/hostname": "saxvm\n",
	}
	for _, d := range []string{"/etc", "/root"} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", d, err)
		}
	}
	for path, content := range files {
		if keepExisting[path] && fileExists(path) {
			continue // the root image ships its own users and groups
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", path, err)
		}
	}
	return nil
}
