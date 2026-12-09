//go:build darwin

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/asc/sax/machine/proto"
)

// sockSpec is one -sock value: HOSTPATH:GUESTPATH, both unix sockets.
type sockSpec struct {
	HostPath  string
	GuestPath string
}

func (s sockSpec) String() string { return s.HostPath + " -> guest:" + s.GuestPath }

// sockList implements flag.Value so -sock can be repeated.
type sockList []sockSpec

func (l *sockList) String() string {
	parts := make([]string, len(*l))
	for i, s := range *l {
		parts[i] = s.String()
	}
	return strings.Join(parts, ",")
}

func (l *sockList) Set(v string) error {
	s, err := parseSock(v)
	if err != nil {
		return err
	}
	for _, q := range *l {
		if q.HostPath == s.HostPath {
			return fmt.Errorf("-sock %q: host socket %s is already mapped", v, s.HostPath)
		}
	}
	*l = append(*l, s)
	return nil
}

// parseSock accepts HOSTPATH:GUESTPATH. The guest path must be a clean
// absolute path under /run.
func parseSock(v string) (sockSpec, error) {
	i := strings.LastIndex(v, ":")
	if i <= 0 || i == len(v)-1 {
		return sockSpec{}, fmt.Errorf("bad -sock %q: want HOSTPATH:GUESTPATH", v)
	}
	host, guest := v[:i], v[i+1:]
	if !validGuestSock(guest) {
		return sockSpec{}, fmt.Errorf("bad -sock %q: guest path must be a socket under %s", v, proto.SockRoot)
	}
	abs, err := filepath.Abs(host)
	if err != nil {
		return sockSpec{}, fmt.Errorf("bad -sock %q: %w", v, err)
	}
	return sockSpec{HostPath: abs, GuestPath: guest}, nil
}

func validGuestSock(p string) bool { return proto.ValidSockPath(p) }

// startSocks listens on every host socket path, forwarding to guest sockets.
// A leftover socket file from an earlier run is replaced; any other file
// at that path is an error.
func startSocks(socks sockList, d guestDialer, logger *log.Logger) (*forwarder, error) {
	ts := make([]target, len(socks))
	for i, s := range socks {
		if err := removeStaleSocket(s.HostPath); err != nil {
			return nil, fmt.Errorf("-sock %s: %w", s.HostPath, err)
		}
		ts[i] = target{network: "unix", addr: s.HostPath, label: "-sock " + s.String(), req: proto.Connect{Path: s.GuestPath}}
	}
	return startTargets(ts, d, logger)
}

func removeStaleSocket(p string) error {
	fi, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat: %w", err)
	}
	if fi.Mode()&fs.ModeSocket == 0 {
		return fmt.Errorf("%s exists and is not a socket", p)
	}
	if err := os.Remove(p); err != nil {
		return fmt.Errorf("remove stale socket: %w", err)
	}
	return nil
}
