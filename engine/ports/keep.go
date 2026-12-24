package ports

import (
	"fmt"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
)

// Keeper holds listening sockets across engine restarts (systemd's file
// descriptor store, engine/fdstore): a port the engine published is still
// listening while it restarts, so the kernel queues new connections
// instead of refusing them, and the next engine serves them.
type Keeper interface {
	// Take hands over the socket kept under name (nil if none).
	Take(name string) *os.File
	// Keep stores a duplicate of f under name.
	Keep(name string, f *os.File) error
	// Remove drops what is kept under name.
	Remove(name string) error
}

// NewWithKeeper is NewWithListen whose listeners k keeps across restarts.
func NewWithKeeper(listen func(network, addr string) (net.Listener, error), k Keeper) *Proxy {
	p := NewWithListen(listen)
	p.keeper = k
	return p
}

// keepName is a listener's name in the keeper: "port-tcp-0.0.0.0-8080".
func keepName(addr string) string {
	return "port-tcp-" + strings.ReplaceAll(addr, ":", "-")
}

// open listens on addr ("ip:port"), reusing the socket kept for it.
func (p *Proxy) open(addr string) (net.Listener, error) {
	if p.keeper == nil {
		return p.listen("tcp", addr)
	}
	name := keepName(addr)
	if f := p.keeper.Take(name); f != nil {
		ln, err := net.FileListener(f)
		_ = f.Close()
		if err == nil && samePort(ln.Addr(), addr) {
			return ln, nil
		}
		if err == nil {
			ln.Close()
		}
		_ = p.keeper.Remove(name)
		log.Printf("ports: kept socket %s unusable, listening anew", name)
	}
	ln, err := p.listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	if err := p.keep(name, ln); err != nil {
		log.Printf("ports: %s: %v (it closes while the engine restarts)", addr, err)
	}
	return ln, nil
}

// keep stores ln in the keeper.
func (p *Proxy) keep(name string, ln net.Listener) error {
	fl, ok := ln.(interface{ File() (*os.File, error) })
	if !ok {
		return fmt.Errorf("listener %T has no descriptor", ln)
	}
	f, err := fl.File()
	if err != nil {
		return err
	}
	defer f.Close()
	return p.keeper.Keep(name, f)
}

// forget drops a closed listener from the keeper.
func (p *Proxy) forget(addr string) {
	if p.keeper == nil {
		return
	}
	if err := p.keeper.Remove(keepName(addr)); err != nil {
		log.Printf("ports: forget %s: %v", addr, err)
	}
}

// samePort reports whether a is a TCP address on addr's port.
func samePort(a net.Addr, addr string) bool {
	t, ok := a.(*net.TCPAddr)
	_, port, err := net.SplitHostPort(addr)
	return ok && err == nil && strconv.Itoa(t.Port) == port
}
