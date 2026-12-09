//go:build linux

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/mdlayher/vsock"
	"golang.org/x/sys/unix"

	"github.com/asc/sax/machine/proto"
)

// loopbackUp brings up "lo"; the kernel then assigns 127.0.0.1/8 and ::1 itself.
func loopbackUp() error {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("socket: %w", err)
	}
	defer unix.Close(fd)
	ifr, err := unix.NewIfreq("lo")
	if err != nil {
		return fmt.Errorf("ifreq: %w", err)
	}
	if err := unix.IoctlIfreq(fd, unix.SIOCGIFFLAGS, ifr); err != nil {
		return fmt.Errorf("get lo flags: %w", err)
	}
	ifr.SetUint16(ifr.Uint16() | unix.IFF_UP)
	if err := unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, ifr); err != nil {
		return fmt.Errorf("set lo up: %w", err)
	}
	return nil
}

// serveForwards accepts host connections on vsock ForwardPort and splices
// each one to a TCP port on the guest's loopback.
func serveForwards() {
	ln, err := vsock.Listen(proto.ForwardPort, nil)
	if err != nil {
		logf("listen forward vsock: %v", err)
		return
	}
	for {
		c, err := ln.Accept()
		if err != nil {
			logf("accept forward: %v", err)
			continue
		}
		go forward(c)
	}
}

func forward(c net.Conn) {
	defer c.Close()
	typ, b, err := proto.Read(c)
	if err != nil || typ != proto.TypeConnect {
		return
	}
	var req proto.Connect
	if err := json.Unmarshal(b, &req); err != nil || (req.Port == 0) == (req.Path == "") {
		_ = proto.Write(c, proto.TypeError, []byte("bad connect request"))
		return
	}
	target, err := dialTarget(req)
	if err != nil {
		_ = proto.Write(c, proto.TypeError, []byte(err.Error()))
		return
	}
	defer target.Close()
	if err := proto.Write(c, proto.TypeOutput, []byte("ok")); err != nil {
		return
	}
	splice(c, target)
}

// dialTarget opens the guest end: a loopback TCP port or a unix socket
// under proto.SockRoot.
func dialTarget(req proto.Connect) (net.Conn, error) {
	if req.Path == "" {
		return dialLocal(req.Port)
	}
	if !proto.ValidSockPath(req.Path) {
		return nil, fmt.Errorf("socket path %q not allowed", req.Path)
	}
	c, err := net.DialTimeout("unix", req.Path, 2*time.Second)
	if err != nil {
		return nil, fmt.Errorf("guest socket %s: %w", req.Path, err)
	}
	return c, nil
}

// dialLocal tries IPv4 then IPv6 loopback, so servers bound to either work.
func dialLocal(port uint16) (net.Conn, error) {
	p := strconv.Itoa(int(port))
	c, err4 := net.DialTimeout("tcp", "127.0.0.1:"+p, 2*time.Second)
	if err4 == nil {
		return c, nil
	}
	c, err6 := net.DialTimeout("tcp", "[::1]:"+p, 2*time.Second)
	if err6 == nil {
		return c, nil
	}
	return nil, fmt.Errorf("guest port %d: %w", port, err4)
}

type halfCloser interface{ CloseWrite() error }

// splice copies both ways and propagates half-closes.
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

// serveMain is the "sax-init serve PORT DIR" test helper: a static file server.
func serveMain(args []string) {
	if len(args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: sax-init serve PORT DIR")
		os.Exit(2)
	}
	addr := ":" + args[0]
	fmt.Printf("serving %s on %s\n", args[1], addr)
	if err := http.ListenAndServe(addr, http.FileServer(http.Dir(args[1]))); err != nil {
		fmt.Fprintln(os.Stderr, "serve:", err)
		os.Exit(1)
	}
}
