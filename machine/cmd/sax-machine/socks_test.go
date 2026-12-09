//go:build darwin

package main

import (
	"encoding/json"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/asc/sax/machine/proto"
)

func TestParseSock(t *testing.T) {
	tests := []struct {
		in      string
		want    sockSpec
		wantErr bool
	}{
		{in: "/tmp/a.sock:/run/a.sock", want: sockSpec{HostPath: "/tmp/a.sock", GuestPath: "/run/a.sock"}},
		{in: "rel.sock:/run/x/y.sock", want: sockSpec{HostPath: abs(t, "rel.sock"), GuestPath: "/run/x/y.sock"}},
		{in: "/tmp/a.sock", wantErr: true},
		{in: ":/run/a.sock", wantErr: true},
		{in: "/tmp/a.sock:run/a.sock", wantErr: true},
		{in: "/tmp/a.sock:/etc/passwd", wantErr: true},
		{in: "/tmp/a.sock:/run/../etc/x", wantErr: true},
		{in: "/tmp/a.sock:/run/", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := parseSock(tt.in)
			if (err != nil) != tt.wantErr {
				t.Fatalf("parseSock(%q) err = %v, wantErr %v", tt.in, err, tt.wantErr)
			}
			if err == nil && got != tt.want {
				t.Fatalf("parseSock(%q) = %+v, want %+v", tt.in, got, tt.want)
			}
		})
	}
}

func abs(t *testing.T, p string) string {
	t.Helper()
	a, err := filepath.Abs(p)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// shortTempDir keeps unix socket paths under macOS's 104-byte limit.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "saxvm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestSockListRejectsDuplicateHostPath(t *testing.T) {
	var l sockList
	if err := l.Set("/tmp/a.sock:/run/a.sock"); err != nil {
		t.Fatal(err)
	}
	if err := l.Set("/tmp/a.sock:/run/b.sock"); err == nil {
		t.Fatal("want duplicate host path error")
	}
}

// pathGuest is a fake guest forward service that answers unix-path connects
// with an echo of the requested path, then echoes bytes.
type pathGuest struct{ t *testing.T }

func (g pathGuest) dialGuest() (net.Conn, error) {
	host, guest := net.Pipe()
	go func() {
		defer guest.Close()
		typ, b, err := proto.Read(guest)
		if err != nil || typ != proto.TypeConnect {
			return
		}
		var req proto.Connect
		if err := json.Unmarshal(b, &req); err != nil || req.Path == "" {
			_ = proto.Write(guest, proto.TypeError, []byte("want path"))
			return
		}
		_ = proto.Write(guest, proto.TypeOutput, []byte("ok"))
		_, _ = guest.Write([]byte(req.Path + "\n"))
		_, _ = io.Copy(guest, guest)
	}()
	return host, nil
}

func TestSockForwardEndToEnd(t *testing.T) {
	dir := shortTempDir(t)
	hostSock := filepath.Join(dir, "a.sock")
	socks := sockList{{HostPath: hostSock, GuestPath: "/run/a.sock"}}
	f, err := startSocks(socks, pathGuest{t}, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	defer f.close()

	c, err := net.Dial("unix", hostSock)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	buf := make([]byte, len("/run/a.sock\n"))
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatal(err)
	}
	if string(buf) != "/run/a.sock\n" {
		t.Fatalf("guest saw path %q", buf)
	}
}

func TestStartSocksReplacesStaleSocket(t *testing.T) {
	dir := shortTempDir(t)
	hostSock := filepath.Join(dir, "a.sock")
	stale, err := net.Listen("unix", hostSock)
	if err != nil {
		t.Fatal(err)
	}
	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	stale.Close()

	f, err := startSocks(sockList{{HostPath: hostSock, GuestPath: "/run/a.sock"}}, pathGuest{t}, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("stale socket not replaced: %v", err)
	}
	f.close()
}

func TestStartSocksRefusesNonSocketFile(t *testing.T) {
	dir := shortTempDir(t)
	p := filepath.Join(dir, "file")
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := startSocks(sockList{{HostPath: p, GuestPath: "/run/a.sock"}}, pathGuest{t}, log.New(io.Discard, "", 0)); err == nil {
		t.Fatal("want error for a regular file at the socket path")
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("regular file was removed: %v", err)
	}
}
