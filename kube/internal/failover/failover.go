// Package failover lets a client of the API server go on through another
// control-plane server when the one it uses fails: its connections are
// dialed to the servers in turn, from the last that answered. Every
// server's certificate carries ServerName, so whichever answers is
// checked against the cluster's CA as the one the kubeconfig names.
package failover

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"k8s.io/client-go/rest"
)

// ServerName is a name every API server's certificate holds: the
// kubernetes service's, as Kubernetes' API servers' certificates do.
const ServerName = "kubernetes.default.svc"

// File is the servers' list, in a data directory.
const File = "servers"

// dialTimeout bounds trying one server.
const dialTimeout = 3 * time.Second

// Dialer dials the API servers in turn. Its methods are safe for
// concurrent use.
type Dialer struct {
	file string

	mu      sync.Mutex
	servers []string             // host:port
	next    int                  // the one that last answered
	down    map[string]time.Time // servers set aside, until when
	conns   map[*conn]struct{}
	dial    func(ctx context.Context, network, addr string) (net.Conn, error)
	now     func() time.Time
}

// conn is a connection the dialer made: it closes those to a server that
// leaves the list or fails its probe.
type conn struct {
	net.Conn
	d    *Dialer
	addr string
	once sync.Once
}

func (c *conn) Close() error {
	c.once.Do(func() {
		c.d.mu.Lock()
		delete(c.d.conns, c)
		c.d.mu.Unlock()
	})
	return c.Conn.Close()
}

// New is a dialer for the servers listed in file (if any) and seed (the
// kubeconfig's, host:port); Set keeps file up to date.
func New(file, seed string) *Dialer {
	d := &Dialer{file: file, dial: (&net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}).DialContext,
		down: map[string]time.Time{}, conns: map[*conn]struct{}{}, now: time.Now}
	if b, err := os.ReadFile(file); err == nil {
		d.servers = parse(string(b))
	}
	if seed != "" && !slices.Contains(d.servers, seed) {
		d.servers = append([]string{seed}, d.servers...)
	}
	return d
}

func parse(s string) []string {
	var out []string
	for _, l := range strings.Fields(s) {
		if _, _, err := net.SplitHostPort(l); err == nil && !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	return out
}

// Servers are the servers it dials, host:port.
func (d *Dialer) Servers() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.servers)
}

// Set replaces the servers (host:port) and saves them; an empty list
// keeps the current one.
func (d *Dialer) Set(servers []string) error {
	list := parse(strings.Join(servers, "\n"))
	if len(list) == 0 {
		return nil
	}
	slices.Sort(list)
	d.mu.Lock()
	if slices.Equal(list, d.servers) {
		d.mu.Unlock()
		return nil
	}
	cur := ""
	if len(d.servers) > 0 {
		cur = d.servers[d.next%len(d.servers)]
	}
	d.servers, d.next = list, max(slices.Index(list, cur), 0)
	gone := d.connsTo(func(addr string) bool { return !slices.Contains(list, addr) })
	d.mu.Unlock()
	closeAll(gone)
	if d.file == "" {
		return nil
	}
	return writeFile(d.file, []byte(strings.Join(list, "\n")+"\n"))
}

// DialContext dials the servers in turn, from the last that answered,
// whatever address it is asked for (the kubeconfig's server's).
func (d *Dialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	d.mu.Lock()
	servers, start := slices.Clone(d.servers), d.next
	now, down := d.now(), make(map[string]bool, len(d.down))
	for a, until := range d.down {
		down[a] = now.Before(until)
	}
	d.mu.Unlock()
	if len(servers) == 0 {
		servers = []string{addr}
	}
	// those set aside last, in case none other answers
	order := make([]int, 0, len(servers))
	for pass := 0; pass < 2; pass++ {
		for i := range servers {
			if k := (start + i) % len(servers); down[servers[k]] == (pass == 1) {
				order = append(order, k)
			}
		}
	}
	var errs []error
	for _, k := range order {
		c, err := d.dial(ctx, network, servers[k])
		if err == nil {
			d.mu.Lock()
			if k < len(d.servers) && d.servers[k] == servers[k] {
				d.next = k
			}
			tc := &conn{Conn: c, d: d, addr: servers[k]}
			d.conns[tc] = struct{}{}
			d.mu.Unlock()
			return tc, nil
		}
		errs = append(errs, err)
		if ctx.Err() != nil {
			break
		}
	}
	return nil, fmt.Errorf("no API server answered: %w", errors.Join(errs...))
}

// connsTo is the connections to addresses that match; the caller holds
// mu.
func (d *Dialer) connsTo(match func(addr string) bool) []*conn {
	var out []*conn
	for c := range d.conns {
		if match(c.addr) {
			out = append(out, c)
		}
	}
	return out
}

func closeAll(cs []*conn) {
	for _, c := range cs {
		_ = c.Close()
	}
}

// SetAside stops dialing addr for a while, unless no other answers, and
// closes the connections to it: a server that answers but cannot serve
// (it lost its quorum).
func (d *Dialer) SetAside(addr string, until time.Time) {
	d.mu.Lock()
	d.down[addr] = until
	if len(d.servers) > 0 && d.servers[d.next%len(d.servers)] == addr {
		d.next = (d.next + 1) % len(d.servers)
	}
	gone := d.connsTo(func(a string) bool { return a == addr })
	d.mu.Unlock()
	closeAll(gone)
}

// current is the server dialed first.
func (d *Dialer) current() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.servers) == 0 {
		return ""
	}
	return d.servers[d.next%len(d.servers)]
}

// Configure makes conf dial through d and check the server's
// certificate for ServerName.
func Configure(conf *rest.Config, d *Dialer) {
	conf.Dial = d.DialContext
	if conf.TLSClientConfig.ServerName == "" {
		conf.TLSClientConfig.ServerName = ServerName
	}
}

// HostPort is a server URL's host:port (443 by default).
func HostPort(server string) (string, error) {
	u, err := url.Parse(server)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("server %q isn't a URL", server)
	}
	if u.Port() == "" {
		return net.JoinHostPort(u.Hostname(), "443"), nil
	}
	return u.Host, nil
}

func writeFile(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-"+filepath.Base(path))
	if err != nil {
		return err
	}
	_, err = tmp.Write(b)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), 0o644)
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
		return fmt.Errorf("save the API servers: %w", err)
	}
	return nil
}
