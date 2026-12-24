// Package ports publishes container ports: a userland proxy (like
// dockerd's docker-proxy) that listens on host ports and forwards to the
// container's address, plus the list of what is published, which the
// machine mirrors on the Mac.
package ports

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"sync"
	"time"
)

// Ephemeral host ports, as Linux's default ip_local_port_range.
const (
	EphemeralLow  = 32768
	EphemeralHigh = 60999
	dialTimeout   = 5 * time.Second
)

// Binding is one requested publication: HostPortLow..HostPortHigh (both 0
// means any ephemeral port) to ContainerPort.
type Binding struct {
	HostIP                    string // "" = all addresses
	HostPortLow, HostPortHigh uint16
	ContainerPort             uint16
}

// Mapping is a published port.
type Mapping struct {
	ContainerID   string `json:"container"`
	Proto         string `json:"proto"`
	HostIP        string `json:"host_ip"`
	HostPort      uint16 `json:"host_port"`
	ContainerPort uint16 `json:"container_port"`
	Target        string `json:"-"` // container address:port
}

type published struct {
	m  Mapping
	ln net.Listener

	mu     sync.Mutex
	conns  map[net.Conn]struct{} // client and container sides of open connections
	closed bool
}

// track records c for close; false once the mapping is gone.
func (d *published) track(c net.Conn) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return false
	}
	d.conns[c] = struct{}{}
	return true
}

func (d *published) untrack(c net.Conn) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.conns, c)
}

// target is where new connections go; Move changes it.
func (d *published) target() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.m.Target
}

// listenAddr is where d listens ("0.0.0.0:8080").
func (d *published) listenAddr() string {
	return net.JoinHostPort(bindAddr(d.m.HostIP), strconv.Itoa(int(d.m.HostPort)))
}

// close stops accepting and drops open connections, as stopping
// docker-proxy does.
func (d *published) close() {
	d.mu.Lock()
	d.closed = true
	conns := d.conns
	d.conns = nil
	d.mu.Unlock()
	_ = d.ln.Close()
	for c := range conns {
		_ = c.Close()
	}
}

// Proxy owns the host listeners.
type Proxy struct {
	mu      sync.Mutex
	byCtr   map[string][]*published
	subs    map[int]chan struct{}
	nextID  int
	cursor  int
	listen  func(network, addr string) (net.Listener, error)
	dial    func(network, addr string, timeout time.Duration) (net.Conn, error)
	exposer Exposer // rootless: also opens each port on the host; nil: none
	keeper  Keeper  // keeps listeners across engine restarts; nil: none
}

// New returns an empty proxy.
func New() *Proxy { return NewWithListen(net.Listen) }

// NewWithListen is New with its own listen function (tests bind loopback).
func NewWithListen(listen func(network, addr string) (net.Listener, error)) *Proxy {
	return &Proxy{byCtr: map[string][]*published{}, subs: map[int]chan struct{}{}, cursor: EphemeralLow,
		listen: listen, dial: net.DialTimeout}
}

// NewWithExposer is NewWithListen whose ports x also exposes on the host,
// on the address each binding asked for (under rootlesskit the listeners
// are in its network namespace).
func NewWithExposer(listen func(network, addr string) (net.Listener, error), x Exposer) *Proxy {
	p := NewWithListen(listen)
	p.exposer = x
	return p
}

// bindAddr is where the proxy listens for a requested host IP: loopback
// stays loopback; anything else (all addresses, or a Mac address the
// guest does not have) listens on all addresses.
func bindAddr(hostIP string) string {
	if a, err := netip.ParseAddr(hostIP); err == nil && a.IsLoopback() {
		return "127.0.0.1"
	}
	return "0.0.0.0"
}

// Publish listens on every binding and forwards to target. Either all
// bindings are published or none is.
func (p *Proxy) Publish(ctr string, target netip.Addr, bs []Binding) ([]Mapping, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.byCtr[ctr]) > 0 {
		return nil, fmt.Errorf("ports of %s are already published", short(ctr))
	}
	var done []*published
	fail := func(err error) ([]Mapping, error) {
		for _, d := range done {
			d.close()
			p.forget(d.listenAddr())
		}
		return nil, err
	}
	for _, b := range bs {
		ln, port, err := p.bind(b)
		if err != nil {
			return fail(err)
		}
		m := Mapping{ContainerID: ctr, Proto: "tcp", HostIP: displayIP(b.HostIP), HostPort: port, ContainerPort: b.ContainerPort,
			Target: netip.AddrPortFrom(target, b.ContainerPort).String()}
		done = append(done, &published{m: m, ln: ln, conns: map[net.Conn]struct{}{}})
	}
	out := make([]Mapping, len(done))
	for i, d := range done {
		out[i] = d.m
		go p.serve(d)
	}
	p.byCtr[ctr] = done
	p.notifyLocked()
	return out, nil
}

func displayIP(ip string) string {
	if ip == "" {
		return "0.0.0.0"
	}
	return ip
}

// bind listens on the binding's port, or the first free port of its
// range (any ephemeral port when none was given).
func (p *Proxy) bind(b Binding) (net.Listener, uint16, error) {
	addr := bindAddr(b.HostIP)
	if b.HostPortLow != 0 && b.HostPortLow == b.HostPortHigh {
		if p.usedLocked(b.HostPortLow) {
			return nil, 0, allocated(b, b.HostPortLow)
		}
		ln, err := p.open(net.JoinHostPort(addr, strconv.Itoa(int(b.HostPortLow))))
		if err != nil {
			return nil, 0, allocated(b, b.HostPortLow)
		}
		if p.exposer != nil {
			if ln, err = p.expose(ln, b, b.HostPortLow); err != nil {
				return nil, 0, fmt.Errorf("Bind for %s:%d failed: %w", displayIP(b.HostIP), b.HostPortLow, err)
			}
		}
		return ln, b.HostPortLow, nil
	}
	lo, hi := int(b.HostPortLow), int(b.HostPortHigh)
	start := lo
	if lo == 0 {
		lo, hi, start = EphemeralLow, EphemeralHigh, p.cursor
	}
	var lastErr error // the host side's, under rootlesskit
	for i := 0; i <= hi-lo; i++ {
		port := lo + (start-lo+i)%(hi-lo+1)
		if p.usedLocked(uint16(port)) {
			continue
		}
		if ln, err := p.open(net.JoinHostPort(addr, strconv.Itoa(port))); err == nil {
			if p.exposer != nil {
				if ln, err = p.expose(ln, b, uint16(port)); err != nil {
					lastErr = err
					continue
				}
			}
			if b.HostPortLow == 0 {
				p.cursor = port + 1
				if p.cursor > EphemeralHigh {
					p.cursor = EphemeralLow
				}
			}
			return ln, uint16(port), nil
		}
	}
	if lastErr != nil {
		return nil, 0, fmt.Errorf("Bind for %s:%d-%d failed: %w", displayIP(b.HostIP), lo, hi, lastErr)
	}
	return nil, 0, fmt.Errorf("Bind for %s:%d-%d failed: all ports are allocated", displayIP(b.HostIP), lo, hi)
}

func allocated(b Binding, port uint16) error {
	return fmt.Errorf("Bind for %s:%d failed: port is already allocated", displayIP(b.HostIP), port)
}

func (p *Proxy) usedLocked(port uint16) bool {
	for _, ps := range p.byCtr {
		for _, x := range ps {
			if x.m.HostPort == port {
				return true
			}
		}
	}
	return false
}

// serve accepts until Unpublish; other accept errors (such as running
// out of file descriptors) are retried with a backoff, as net/http does.
func (p *Proxy) serve(d *published) {
	var delay time.Duration
	for {
		c, err := d.ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			delay = min(max(2*delay, 5*time.Millisecond), time.Second)
			time.Sleep(delay)
			continue
		}
		delay = 0
		go p.forward(d, c)
	}
}

func (p *Proxy) forward(d *published, c net.Conn) {
	defer c.Close()
	if !d.track(c) {
		return
	}
	defer d.untrack(c)
	t, err := p.dial("tcp", d.target(), dialTimeout)
	if err != nil {
		return
	}
	defer t.Close()
	if !d.track(t) {
		return
	}
	defer d.untrack(t)
	splice(c, t)
}

type halfCloser interface{ CloseWrite() error }

// splice copies both ways, passing half-closes on.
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

// Unpublish closes a container's listeners; open connections finish.
func (p *Proxy) Unpublish(ctr string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	ps, ok := p.byCtr[ctr]
	if !ok {
		return
	}
	for _, x := range ps {
		x.close()
		p.forget(x.listenAddr())
	}
	delete(p.byCtr, ctr)
	p.notifyLocked()
}

// Snapshot lists every published port, ordered by host port.
func (p *Proxy) Snapshot() []Mapping {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := []Mapping{}
	for _, ps := range p.byCtr {
		for _, x := range ps {
			out = append(out, x.m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].HostPort < out[j].HostPort })
	return out
}

// Watch signals (coalesced) after every change until stop is called.
func (p *Proxy) Watch() (<-chan struct{}, func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	id := p.nextID
	p.nextID++
	ch := make(chan struct{}, 1)
	p.subs[id] = ch
	return ch, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		delete(p.subs, id)
	}
}

func (p *Proxy) notifyLocked() {
	for _, ch := range p.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func short(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// Loopback listens like net.Listen but on 127.0.0.1 only, whatever
// address is asked for: for tests.
func Loopback(network, addr string) (net.Listener, error) {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	return net.Listen(network, "127.0.0.1:"+port)
}
