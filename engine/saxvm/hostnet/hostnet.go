//go:build linux

// Package hostnet wires a saxvm VM into its container's network namespace:
// each interface CNI made (a veth) gets a tap the VM uses, with tc
// redirecting every frame between the two, and the guest takes over the
// veth's MAC, addresses and routes.
package hostnet

import (
	"errors"
	"fmt"
	"os"
	"runtime"

	"github.com/asc/sax/engine/saxvm/proto"
	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netns"
	"golang.org/x/sys/unix"
)

// tapPrefix names the taps, after the veth they mirror.
const tapPrefix = "saxtap"

// NIC is one wired interface: the tap for the VM and what the guest sets.
type NIC struct {
	Tap  *os.File
	Link proto.Link
}

// Setup wires every non-loopback interface in the namespace at nsPath. An
// empty nsPath (no network) wires nothing.
func Setup(nsPath string) (nics []NIC, err error) {
	if nsPath == "" {
		return nil, nil
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	orig, err := netns.Get()
	if err != nil {
		return nil, fmt.Errorf("current netns: %w", err)
	}
	defer orig.Close()
	target, err := netns.GetFromPath(nsPath)
	if err != nil {
		return nil, fmt.Errorf("netns %s: %w", nsPath, err)
	}
	defer target.Close()
	if err := netns.Set(target); err != nil {
		return nil, fmt.Errorf("enter netns: %w", err)
	}
	defer func() {
		if rerr := netns.Set(orig); rerr != nil {
			// this thread must not run anything else: let it die locked
			err = errors.Join(err, fmt.Errorf("leave netns: %w", rerr))
			runtime.LockOSThread()
		}
	}()
	defer func() {
		if err != nil {
			for _, n := range nics {
				n.Tap.Close()
			}
			nics = nil
		}
	}()
	links, err := netlink.LinkList()
	if err != nil {
		return nil, fmt.Errorf("list links: %w", err)
	}
	for i, l := range links {
		if !wireable(l) {
			continue
		}
		n, err := wire(l, fmt.Sprintf("%s%d", tapPrefix, i))
		if err != nil {
			return nics, fmt.Errorf("%s: %w", l.Attrs().Name, err)
		}
		nics = append(nics, n)
	}
	return nics, nil
}

// wireable picks the Ethernet links CNI made: not loopback, not a tap, and
// with a MAC (tunnel devices like tunl0 or sit0 exist in every namespace
// once their modules are loaded, and have none).
func wireable(l netlink.Link) bool {
	a := l.Attrs()
	return a.Flags&unix.IFF_LOOPBACK == 0 && l.Type() != "tuntap" && len(a.HardwareAddr) == 6 && a.EncapType == "ether"
}

func wire(veth netlink.Link, tapName string) (NIC, error) {
	link, err := describe(veth)
	if err != nil {
		return NIC{}, err
	}
	tap := &netlink.Tuntap{
		LinkAttrs:  netlink.LinkAttrs{Name: tapName, MTU: veth.Attrs().MTU},
		Mode:       netlink.TUNTAP_MODE_TAP,
		Flags:      netlink.TUNTAP_NO_PI | netlink.TUNTAP_VNET_HDR | netlink.TUNTAP_ONE_QUEUE,
		Queues:     1,
		NonPersist: true,
	}
	if err := netlink.LinkAdd(tap); err != nil {
		return NIC{}, fmt.Errorf("create tap: %w", err)
	}
	if len(tap.Fds) != 1 {
		return NIC{}, errors.New("create tap: no queue fd")
	}
	fail := func(err error) (NIC, error) {
		tap.Fds[0].Close()
		return NIC{}, err
	}
	if err := netlink.LinkSetUp(tap); err != nil {
		return fail(fmt.Errorf("tap up: %w", err))
	}
	if err := redirect(veth.Attrs().Index, tap.Attrs().Index); err != nil {
		return fail(err)
	}
	if err := redirect(tap.Attrs().Index, veth.Attrs().Index); err != nil {
		return fail(err)
	}
	return NIC{Tap: tap.Fds[0], Link: link}, nil
}

// describe reads what the guest needs: name, MAC, MTU, IPv4 addresses and
// the routes the kernel would not add by itself.
func describe(l netlink.Link) (proto.Link, error) {
	a := l.Attrs()
	out := proto.Link{Name: a.Name, MAC: a.HardwareAddr.String(), MTU: a.MTU}
	addrs, err := netlink.AddrList(l, netlink.FAMILY_V4)
	if err != nil {
		return out, fmt.Errorf("addresses: %w", err)
	}
	for _, ad := range addrs {
		out.Addrs = append(out.Addrs, ad.IPNet.String())
	}
	routes, err := netlink.RouteList(l, netlink.FAMILY_V4)
	if err != nil {
		return out, fmt.Errorf("routes: %w", err)
	}
	for _, r := range routes {
		if r.Protocol == unix.RTPROT_KERNEL {
			continue // the subnet route comes with the address
		}
		pr := proto.Route{}
		if r.Dst != nil && !isDefault(r.Dst.String()) {
			pr.Dst = r.Dst.String()
		}
		if r.Gw != nil {
			pr.Gw = r.Gw.String()
		}
		out.Routes = append(out.Routes, pr)
	}
	return out, nil
}

func isDefault(dst string) bool { return dst == "0.0.0.0/0" }

// redirect sends every frame arriving on from out of to.
func redirect(from, to int) error {
	ingress := &netlink.Ingress{QdiscAttrs: netlink.QdiscAttrs{
		LinkIndex: from, Parent: netlink.HANDLE_INGRESS, Handle: netlink.MakeHandle(0xffff, 0),
	}}
	if err := netlink.QdiscAdd(ingress); err != nil && !errors.Is(err, unix.EEXIST) {
		return fmt.Errorf("ingress qdisc: %w", err)
	}
	filter := &netlink.U32{
		FilterAttrs: netlink.FilterAttrs{
			LinkIndex: from, Parent: netlink.MakeHandle(0xffff, 0), Priority: 1, Protocol: unix.ETH_P_ALL,
		},
		Actions: []netlink.Action{&netlink.MirredAction{
			ActionAttrs:  netlink.ActionAttrs{Action: netlink.TC_ACT_STOLEN},
			MirredAction: netlink.TCA_EGRESS_REDIR,
			Ifindex:      to,
		}},
	}
	if err := netlink.FilterAdd(filter); err != nil {
		return fmt.Errorf("redirect filter: %w", err)
	}
	return nil
}
