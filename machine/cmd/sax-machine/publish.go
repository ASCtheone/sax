//go:build darwin

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/asc/sax/machine/proto"
)

// engineSock is sax-engine's API socket in the guest.
const engineSock = "/run/sax/engine.sock"

// published is one port of the engine's GET /sax/ports.
type published struct {
	HostIP   string `json:"host_ip"`
	HostPort uint16 `json:"host_port"`
}

type portSnapshot struct {
	Ports []published `json:"ports"`
}

// macAddr is where the Mac listens for a published port: the engine's
// host IP when it is an address the Mac can bind (0.0.0.0 like Docker
// Desktop, loopback, or one of the Mac's own), keyed by that address.
func (p published) macAddr() string {
	ip := p.HostIP
	if ip == "" {
		ip = "0.0.0.0"
	}
	return net.JoinHostPort(ip, strconv.Itoa(int(p.HostPort)))
}

// portMirror opens a Mac listener for every port the engine publishes,
// forwarding to the same port in the guest (the engine's proxy).
type portMirror struct {
	fwd    *forwarder
	logf   func(format string, args ...any)
	listen func(network, addr string) (net.Listener, error)
	retry  time.Duration // reconnect and bind-retry interval

	mu     sync.Mutex
	lns    map[string]net.Listener // by macAddr
	want   []published             // the last snapshot
	failed bool                    // a port of want could not be bound
	warned map[string]bool         // bind failures already logged

	cancel context.CancelFunc
	done   chan struct{}
}

func newPortMirror(d guestDialer, logger *log.Logger) *portMirror {
	return &portMirror{fwd: &forwarder{dial: d, logf: logger.Printf}, logf: logger.Printf, listen: net.Listen,
		retry: time.Second, lns: map[string]net.Listener{}, warned: map[string]bool{}}
}

// start follows the engine until stop.
func (pm *portMirror) start() {
	ctx, cancel := context.WithCancel(context.Background())
	pm.cancel, pm.done = cancel, make(chan struct{})
	go func() {
		defer close(pm.done)
		var wg sync.WaitGroup
		wg.Add(1)
		go func() { defer wg.Done(); pm.retryBinds(ctx) }()
		pm.run(ctx)
		wg.Wait() // no retry may reopen a port after stop
	}()
}

// retryBinds applies the last snapshot again while one of its ports
// could not be bound (taken on the Mac): snapshots only come on changes.
func (pm *portMirror) retryBinds(ctx context.Context) {
	t := time.NewTicker(pm.retry * 2)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			pm.mu.Lock()
			failed, want := pm.failed, pm.want
			pm.mu.Unlock()
			if failed {
				pm.apply(want)
			}
		}
	}
}

// stop ends the follow and closes every listener.
func (pm *portMirror) stop() {
	pm.cancel()
	<-pm.done
	pm.apply(nil)
	pm.fwd.wg.Wait()
}

// run reconnects until ctx ends: the engine starts after the machine and
// may restart; listeners stay up meanwhile (it republishes the same ports).
func (pm *portMirror) run(ctx context.Context) {
	client := &http.Client{Transport: &http.Transport{DialContext: pm.dialEngine}}
	last := ""
	for {
		err := pm.follow(ctx, client)
		if ctx.Err() != nil {
			return
		}
		if msg := fmt.Sprint(err); err != nil && msg != last { // the engine may be down for a while: log changes only
			pm.logf("ports: %v", err)
			last = msg
		} else if err == nil {
			last = ""
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(pm.retry):
		}
	}
}

// dialEngine opens the guest's engine socket; ctx ends a stalled dial.
func (pm *portMirror) dialEngine(ctx context.Context, _, _ string) (net.Conn, error) {
	type result struct {
		c   net.Conn
		err error
	}
	ch := make(chan result, 1)
	go func() {
		c, err := pm.fwd.openGuest(proto.Connect{Path: engineSock})
		ch <- result{c, err}
	}()
	select {
	case r := <-ch:
		return r.c, r.err
	case <-ctx.Done():
		go func() { // close the connection if it still arrives
			if r := <-ch; r.c != nil {
				r.c.Close()
			}
		}()
		return nil, ctx.Err()
	}
}

// follow applies every snapshot of one watch stream.
func (pm *portMirror) follow(ctx context.Context, client *http.Client) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://engine/sax/ports?watch=1", nil)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("watch engine ports: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("watch engine ports: %s", resp.Status)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64*1024), 16<<20)
	for sc.Scan() {
		var snap portSnapshot
		if err := json.Unmarshal(sc.Bytes(), &snap); err != nil {
			return fmt.Errorf("decode engine ports: %w", err)
		}
		pm.apply(snap.Ports)
	}
	if err := sc.Err(); err != nil && ctx.Err() == nil {
		return fmt.Errorf("read engine ports: %w", err)
	}
	return nil
}

// apply makes the Mac listeners match ps: it closes what is gone and
// opens what is new. A port the Mac cannot bind is logged and retried by
// retryBinds.
func (pm *portMirror) apply(ps []published) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	pm.want, pm.failed = ps, false
	want := map[string]published{}
	for _, p := range ps {
		want[p.macAddr()] = p
	}
	for addr, ln := range pm.lns {
		if _, ok := want[addr]; !ok {
			_ = ln.Close()
			delete(pm.lns, addr)
		}
	}
	for addr, p := range want {
		if _, ok := pm.lns[addr]; ok {
			continue
		}
		ln, err := pm.listen("tcp", addr)
		if err != nil {
			if !pm.warned[addr] {
				pm.logf("ports: listen %s: %v (retrying)", addr, err)
				pm.warned[addr] = true
			}
			pm.failed = true
			continue
		}
		delete(pm.warned, addr)
		pm.lns[addr] = ln
		pm.fwd.wg.Add(1)
		go pm.fwd.accept(ln, target{network: "tcp", addr: addr, label: "published " + addr, req: proto.Connect{Port: p.HostPort}})
	}
}

// addrs lists the open listeners (for tests and status).
func (pm *portMirror) addrs() []string {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	out := make([]string, 0, len(pm.lns))
	for a := range pm.lns {
		out = append(out, a)
	}
	return out
}
