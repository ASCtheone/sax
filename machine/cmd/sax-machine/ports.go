//go:build darwin

package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/asc/sax/machine/proto"
)

const defaultBindIP = "127.0.0.1"

// portSpec is one -p value: [HOSTIP:]HOSTPORT[:GUESTPORT].
type portSpec struct {
	HostIP    string
	HostPort  uint16
	GuestPort uint16
}

func (p portSpec) hostAddr() string {
	return net.JoinHostPort(p.HostIP, strconv.Itoa(int(p.HostPort)))
}

func (p portSpec) String() string {
	return fmt.Sprintf("%s -> guest:%d", p.hostAddr(), p.GuestPort)
}

// portList implements flag.Value so -p can be repeated.
type portList []portSpec

func (l *portList) String() string {
	parts := make([]string, len(*l))
	for i, p := range *l {
		parts[i] = p.String()
	}
	return strings.Join(parts, ",")
}

func (l *portList) Set(v string) error {
	p, err := parsePort(v)
	if err != nil {
		return err
	}
	for _, q := range *l {
		if q.HostIP == p.HostIP && q.HostPort == p.HostPort {
			return fmt.Errorf("-p %q: host port %d is already mapped", v, p.HostPort)
		}
	}
	*l = append(*l, p)
	return nil
}

// parsePort accepts 8080, 8080:80, 0.0.0.0:8080:80 and [::1]:8080:80.
func parsePort(v string) (portSpec, error) {
	spec := portSpec{HostIP: defaultBindIP}
	rest := v
	if strings.HasPrefix(rest, "[") {
		end := strings.Index(rest, "]:")
		if end < 0 {
			return spec, fmt.Errorf("bad -p %q: want [IP]:HOSTPORT[:GUESTPORT]", v)
		}
		spec.HostIP, rest = rest[1:end], rest[end+2:]
	}
	parts := strings.Split(rest, ":")
	if len(parts) == 3 && spec.HostIP == defaultBindIP && !strings.HasPrefix(v, "[") {
		spec.HostIP, parts = parts[0], parts[1:]
	}
	if len(parts) < 1 || len(parts) > 2 {
		return spec, fmt.Errorf("bad -p %q: want [HOSTIP:]HOSTPORT[:GUESTPORT]", v)
	}
	if net.ParseIP(spec.HostIP) == nil {
		return spec, fmt.Errorf("bad -p %q: %q is not an IP address", v, spec.HostIP)
	}
	var err error
	if spec.HostPort, err = parsePortNum(parts[0]); err != nil {
		return spec, fmt.Errorf("bad -p %q: host %w", v, err)
	}
	spec.GuestPort = spec.HostPort
	if len(parts) == 2 {
		if spec.GuestPort, err = parsePortNum(parts[1]); err != nil {
			return spec, fmt.Errorf("bad -p %q: guest %w", v, err)
		}
	}
	return spec, nil
}

func parsePortNum(s string) (uint16, error) {
	n, err := strconv.ParseUint(s, 10, 16)
	if err != nil || n == 0 {
		return 0, fmt.Errorf("port %q must be 1-65535", s)
	}
	return uint16(n), nil
}

// guestDialer opens a vsock stream to the guest's forward service.
type guestDialer interface {
	dialGuest() (net.Conn, error)
}

// target is one host listener and what the guest should connect it to.
type target struct {
	network, addr string // host side: "tcp" or "unix"
	label         string
	req           proto.Connect
}

// forwarder owns the host listeners for every -p / -sock mapping of one VM.
type forwarder struct {
	dial guestDialer
	logf func(format string, args ...any)
	lns  []net.Listener
	wg   sync.WaitGroup
}

// startForwards binds every -p host port, forwarding to guest TCP ports.
func startForwards(ports portList, d guestDialer, logger *log.Logger) (*forwarder, error) {
	ts := make([]target, len(ports))
	for i, p := range ports {
		ts[i] = target{network: "tcp", addr: p.hostAddr(), label: "-p " + p.String(), req: proto.Connect{Port: p.GuestPort}}
	}
	return startTargets(ts, d, logger)
}

// startTargets binds every host listener first, so a busy address fails the
// run before anything is served, then accepts in the background.
func startTargets(ts []target, d guestDialer, logger *log.Logger) (*forwarder, error) {
	f := &forwarder{dial: d, logf: logger.Printf}
	for _, t := range ts {
		ln, err := net.Listen(t.network, t.addr)
		if err != nil {
			f.close()
			return nil, fmt.Errorf("%s: %w", t.label, err)
		}
		f.lns = append(f.lns, ln)
	}
	for i, t := range ts {
		f.wg.Add(1)
		go f.accept(f.lns[i], t)
	}
	return f, nil
}

// accept serves ln until it is closed; other accept errors (such as
// running out of file descriptors) are logged once and retried with a
// backoff, so a listener never silently stops.
func (f *forwarder) accept(ln net.Listener, t target) {
	defer f.wg.Done()
	var delay time.Duration
	for {
		c, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			if delay == 0 {
				f.logf("%s: accept: %v (retrying)", t.label, err)
			}
			delay = min(max(2*delay, 5*time.Millisecond), time.Second)
			time.Sleep(delay)
			continue
		}
		delay = 0
		go f.handle(c, t)
	}
}

func (f *forwarder) handle(client net.Conn, t target) {
	defer client.Close()
	guest, err := f.openGuest(t.req)
	if err != nil {
		f.logf("%s: %v", t.label, err)
		return
	}
	defer guest.Close()
	splice(client, guest)
}

// openGuest dials the guest forward service and asks for a TCP port or a
// unix socket path.
func (f *forwarder) openGuest(req proto.Connect) (net.Conn, error) {
	c, err := f.dial.dialGuest()
	if err != nil {
		return nil, fmt.Errorf("dial guest: %w", err)
	}
	if err := proto.WriteJSON(c, proto.TypeConnect, req); err != nil {
		c.Close()
		return nil, fmt.Errorf("send connect: %w", err)
	}
	typ, b, err := proto.Read(c)
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("read connect reply: %w", err)
	}
	if typ != proto.TypeOutput {
		c.Close()
		return nil, fmt.Errorf("guest: %s", b)
	}
	return c, nil
}

func (f *forwarder) close() {
	for _, ln := range f.lns {
		_ = ln.Close()
	}
	f.wg.Wait()
}

type halfCloser interface{ CloseWrite() error }

// splice copies both ways and propagates half-closes (HTTP keep-alive, EOFs).
func splice(a, b net.Conn) {
	var wg sync.WaitGroup
	cp := func(dst, src net.Conn) {
		defer wg.Done()
		_, _ = io.Copy(dst, src)
		if hc, ok := dst.(halfCloser); ok {
			_ = hc.CloseWrite()
		} else {
			_ = dst.Close()
		}
	}
	wg.Add(2)
	go cp(a, b)
	go cp(b, a)
	wg.Wait()
}
