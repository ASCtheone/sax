//go:build linux

package agent

import (
	"fmt"
	"net"
	"strings"

	"github.com/asc/sax/engine/saxvm/proto"
	"github.com/vishvananda/netlink"
)

// setupNet brings up lo and configures each link: the virtio-net card with
// its MAC is renamed (eth0...), sized, addressed and routed.
func setupNet(links []proto.Link) error {
	lo, err := netlink.LinkByName("lo")
	if err == nil {
		err = netlink.LinkSetUp(lo)
	}
	if err != nil {
		return fmt.Errorf("lo: %w", err)
	}
	all, err := netlink.LinkList()
	if err != nil {
		return fmt.Errorf("list links: %w", err)
	}
	for _, l := range links {
		link := byMAC(all, l.MAC)
		if link == nil {
			return fmt.Errorf("no network card with MAC %s", l.MAC)
		}
		if err := configure(link, l); err != nil {
			return fmt.Errorf("%s: %w", l.Name, err)
		}
	}
	return nil
}

func byMAC(links []netlink.Link, mac string) netlink.Link {
	for _, l := range links {
		if strings.EqualFold(l.Attrs().HardwareAddr.String(), mac) {
			return l
		}
	}
	return nil
}

func configure(link netlink.Link, l proto.Link) error {
	if link.Attrs().Name != l.Name {
		if err := netlink.LinkSetName(link, l.Name); err != nil {
			return fmt.Errorf("rename: %w", err)
		}
	}
	if l.MTU > 0 {
		if err := netlink.LinkSetMTU(link, l.MTU); err != nil {
			return fmt.Errorf("mtu: %w", err)
		}
	}
	for _, a := range l.Addrs {
		addr, err := netlink.ParseAddr(a)
		if err != nil {
			return err
		}
		if err := netlink.AddrAdd(link, addr); err != nil {
			return fmt.Errorf("address %s: %w", a, err)
		}
	}
	if err := netlink.LinkSetUp(link); err != nil {
		return fmt.Errorf("up: %w", err)
	}
	for _, r := range l.Routes {
		route, err := toRoute(link.Attrs().Index, r)
		if err != nil {
			return err
		}
		if err := netlink.RouteAdd(route); err != nil {
			return fmt.Errorf("route %s via %s: %w", r.Dst, r.Gw, err)
		}
	}
	return nil
}

func toRoute(index int, r proto.Route) (*netlink.Route, error) {
	route := &netlink.Route{LinkIndex: index}
	if r.Dst != "" {
		_, dst, err := net.ParseCIDR(r.Dst)
		if err != nil {
			return nil, fmt.Errorf("route %q: %w", r.Dst, err)
		}
		route.Dst = dst
	}
	if r.Gw != "" {
		gw := net.ParseIP(r.Gw)
		if gw == nil {
			return nil, fmt.Errorf("route gateway %q", r.Gw)
		}
		route.Gw = gw
	} else {
		route.Scope = netlink.SCOPE_LINK
	}
	return route, nil
}
