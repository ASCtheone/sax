package networks

import (
	"fmt"
	"net"
	"net/netip"

	"github.com/moby/moby/api/types/network"

	"github.com/asc/sax/engine/errs"
)

// candidates are Docker's default address pools: 172.17-31.0.0/16, then
// 192.168.0.0/16 cut into /20s.
func candidates() []netip.Prefix {
	var out []netip.Prefix
	for b := 17; b <= 31; b++ {
		out = append(out, netip.PrefixFrom(netip.AddrFrom4([4]byte{172, byte(b), 0, 0}), 16))
	}
	for c := 0; c < 256; c += 16 {
		out = append(out, netip.PrefixFrom(netip.AddrFrom4([4]byte{192, 168, byte(c), 0}), 20))
	}
	return out
}

// pickSubnet returns the first default pool overlapping nothing in used.
func pickSubnet(used []netip.Prefix) (netip.Prefix, error) {
	for _, c := range candidates() {
		if !overlapsAny(c, used) {
			return c, nil
		}
	}
	return netip.Prefix{}, errs.Forbidden("all predefined address pools have been fully subnetted")
}

func overlapsAny(p netip.Prefix, used []netip.Prefix) bool {
	for _, u := range used {
		if p.Overlaps(u) {
			return true
		}
	}
	return false
}

// HostPrefixes lists the networks of the host's interfaces, which new
// networks must not overlap.
func HostPrefixes() []netip.Prefix {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	var out []netip.Prefix
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok {
			if p, err := netip.ParsePrefix(ipn.String()); err == nil && p.Addr().Is4() && !p.Addr().IsLoopback() {
				out = append(out, p.Masked())
			}
		}
	}
	return out
}

// ipamConfig validates a user's IPAM config (IPv4, one subnet) and fills
// the gateway; ok is false when the user gave no subnet.
func ipamConfig(ipam *network.IPAM) (subnet netip.Prefix, gw netip.Addr, rng netip.Prefix, ok bool, err error) {
	if ipam == nil || len(ipam.Config) == 0 {
		return subnet, gw, rng, false, nil
	}
	if ipam.Driver != "" && ipam.Driver != "default" {
		return subnet, gw, rng, false, errs.NotFound(fmt.Sprintf("plugin %q not found", ipam.Driver))
	}
	if len(ipam.Config) > 1 {
		return subnet, gw, rng, false, errs.Invalid("only one IPAM subnet is supported")
	}
	c := ipam.Config[0]
	if !c.Subnet.IsValid() {
		return subnet, gw, rng, false, errs.Invalid("an IPAM config needs a subnet")
	}
	if !c.Subnet.Addr().Is4() {
		return subnet, gw, rng, false, errs.Invalid("IPv6 networks are not supported yet")
	}
	subnet = c.Subnet.Masked()
	if subnet.Bits() > 30 {
		return subnet, gw, rng, false, errs.Invalid(fmt.Sprintf("subnet %s is too small", subnet))
	}
	gw = c.Gateway
	if !gw.IsValid() {
		gw = subnet.Addr().Next()
	} else if !subnet.Contains(gw) {
		return subnet, gw, rng, false, errs.Invalid(fmt.Sprintf("gateway %s is not in subnet %s", gw, subnet))
	}
	if c.IPRange.IsValid() {
		rng = c.IPRange.Masked()
		if !subnet.Contains(rng.Addr()) || rng.Bits() < subnet.Bits() {
			return subnet, gw, rng, false, errs.Invalid(fmt.Sprintf("ip range %s is not in subnet %s", rng, subnet))
		}
	}
	return subnet, gw, rng, true, nil
}

// lastAddr is the last address of p (its broadcast address).
func lastAddr(p netip.Prefix) netip.Addr {
	a := p.Masked().Addr().As4()
	host := uint32(1)<<(32-p.Bits()) - 1
	v := uint32(a[0])<<24 | uint32(a[1])<<16 | uint32(a[2])<<8 | uint32(a[3]) | host
	return netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)})
}
