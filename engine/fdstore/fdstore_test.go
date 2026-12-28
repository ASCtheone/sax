package fdstore

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// notifySock is a fake systemd: it receives sd_notify datagrams and the
// descriptors they carry.
type notifySock struct {
	t    *testing.T
	conn *net.UnixConn
	path string
}

func newNotifySock(t *testing.T) *notifySock {
	t.Helper()
	dir, err := os.MkdirTemp("", "fds") // short: unix socket paths are limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "n")
	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return &notifySock{t: t, conn: conn, path: path}
}

// recv returns the next message and the files it carried.
func (n *notifySock) recv() (string, []*os.File) {
	n.t.Helper()
	buf, oob := make([]byte, 4096), make([]byte, 4096)
	_ = n.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	nb, noob, _, _, err := n.conn.ReadMsgUnix(buf, oob)
	if err != nil {
		n.t.Fatalf("recv: %v", err)
	}
	var files []*os.File
	msgs, err := syscall.ParseSocketControlMessage(oob[:noob])
	if err != nil {
		n.t.Fatal(err)
	}
	for _, m := range msgs {
		fds, err := syscall.ParseUnixRights(&m)
		if err != nil {
			n.t.Fatal(err)
		}
		for _, fd := range fds {
			files = append(files, os.NewFile(uintptr(fd), "received"))
		}
	}
	return string(buf[:nb]), files
}

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

// tcpFile is a listener's descriptor, and the listener for closing.
func tcpFile(t *testing.T) (*os.File, net.Listener) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	f, err := ln.(*net.TCPListener).File()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f, ln
}

func TestDisabledWithoutNotifySocket(t *testing.T) {
	s := open(env(nil), 42, nil)
	if s.Enabled() {
		t.Fatal("enabled without NOTIFY_SOCKET")
	}
	f, _ := tcpFile(t)
	if err := s.Keep("port-a", f); err != nil {
		t.Fatalf("Keep on a disabled store: %v", err)
	}
	if err := s.Remove("port-a"); err != nil {
		t.Fatalf("Remove on a disabled store: %v", err)
	}
	if got := s.Take("port-a"); got != nil {
		t.Fatal("Take found a file in a disabled store")
	}
}

func TestKeepSendsTheDescriptor(t *testing.T) {
	n := newNotifySock(t)
	s := open(env(map[string]string{"NOTIFY_SOCKET": n.path}), 42, nil)
	f, ln := tcpFile(t)
	if err := s.Keep("port-tcp-127.0.0.1-80", f); err != nil {
		t.Fatal(err)
	}
	msg, files := n.recv()
	if msg != "FDSTORE=1\nFDNAME=port-tcp-127.0.0.1-80" {
		t.Fatalf("message %q", msg)
	}
	if len(files) != 1 {
		t.Fatalf("%d files, want 1", len(files))
	}
	defer files[0].Close()
	got, err := net.FileListener(files[0])
	if err != nil {
		t.Fatal(err)
	}
	defer got.Close()
	if got.Addr().String() != ln.Addr().String() {
		t.Fatalf("stored %s, want %s", got.Addr(), ln.Addr())
	}
}

func TestRemoveNamesTheDescriptor(t *testing.T) {
	n := newNotifySock(t)
	s := open(env(map[string]string{"NOTIFY_SOCKET": n.path}), 42, nil)
	if err := s.Remove("port-x"); err != nil {
		t.Fatal(err)
	}
	if msg, files := n.recv(); msg != "FDSTOREREMOVE=1\nFDNAME=port-x" || len(files) != 0 {
		t.Fatalf("message %q with %d files", msg, len(files))
	}
}

func TestBadNames(t *testing.T) {
	n := newNotifySock(t)
	s := open(env(map[string]string{"NOTIFY_SOCKET": n.path}), 42, nil)
	f, _ := tcpFile(t)
	for _, name := range []string{"", "a:b", "a\nb", strings.Repeat("x", 256)} {
		if err := s.Keep(name, f); err == nil {
			t.Errorf("Keep(%q) accepted", name)
		}
		if err := s.Remove(name); err == nil {
			t.Errorf("Remove(%q) accepted", name)
		}
	}
}

func TestInherit(t *testing.T) {
	a, _ := tcpFile(t)
	b, _ := tcpFile(t)
	c, _ := tcpFile(t)
	byFD := map[int]*os.File{3: a, 4: b, 5: c}
	file := func(fd int) *os.File { return byFD[fd] }
	cases := []struct {
		name  string
		env   map[string]string
		taken map[string]bool // names Take finds
	}{
		{"none", map[string]string{}, nil},
		{"other pid", map[string]string{"LISTEN_PID": "7", "LISTEN_FDS": "3", "LISTEN_FDNAMES": "x:y:z"}, nil},
		{"named", map[string]string{"LISTEN_PID": "42", "LISTEN_FDS": "3", "LISTEN_FDNAMES": "port-a:port-b:port-a"},
			map[string]bool{"port-a": true, "port-b": true}},
		{"no names", map[string]string{"LISTEN_PID": "42", "LISTEN_FDS": "2"}, map[string]bool{"unknown": true}},
		{"bad count", map[string]string{"LISTEN_PID": "42", "LISTEN_FDS": "x"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := open(env(tc.env), 42, file)
			for name := range tc.taken {
				if s.Take(name) == nil {
					t.Errorf("Take(%q) = nil", name)
				}
			}
			if s.Take("port-missing") != nil {
				t.Error("Take found a name nobody stored")
			}
		})
	}
}

func TestTakeTwiceHandsOutEach(t *testing.T) {
	a, _ := tcpFile(t)
	b, _ := tcpFile(t)
	byFD := map[int]*os.File{3: a, 4: b}
	s := open(env(map[string]string{"LISTEN_PID": "42", "LISTEN_FDS": "2", "LISTEN_FDNAMES": "p:p"}), 42, func(fd int) *os.File { return byFD[fd] })
	first, second := s.Take("p"), s.Take("p")
	if first == nil || second == nil || first == second {
		t.Fatalf("Take = %v, %v", first, second)
	}
	if s.Take("p") != nil {
		t.Fatal("a third Take found a file")
	}
}

func TestReleaseClosesAndRemovesTheRest(t *testing.T) {
	n := newNotifySock(t)
	a, _ := tcpFile(t)
	b, _ := tcpFile(t)
	byFD := map[int]*os.File{3: a, 4: b}
	s := open(env(map[string]string{"NOTIFY_SOCKET": n.path, "LISTEN_PID": "42", "LISTEN_FDS": "2", "LISTEN_FDNAMES": "port-a:port-b"}), 42,
		func(fd int) *os.File { return byFD[fd] })
	if s.Take("port-a") == nil {
		t.Fatal("port-a missing")
	}
	got := s.Release()
	if len(got) != 1 || got[0] != "port-b" {
		t.Fatalf("Release = %v, want [port-b]", got)
	}
	if msg, _ := n.recv(); msg != "FDSTOREREMOVE=1\nFDNAME=port-b" {
		t.Fatalf("message %q", msg)
	}
	if _, err := b.Stat(); err == nil {
		t.Fatal("released file still open")
	}
	if s.Take("port-b") != nil {
		t.Fatal("Take after Release")
	}
}

func TestOpenClearsTheEnvironment(t *testing.T) {
	t.Setenv("LISTEN_PID", "1")
	t.Setenv("LISTEN_FDS", "0")
	t.Setenv("LISTEN_FDNAMES", "")
	t.Setenv("NOTIFY_SOCKET", "")
	s := Open()
	if s.Enabled() {
		t.Fatal("enabled with an empty NOTIFY_SOCKET")
	}
	for _, k := range []string{"LISTEN_PID", "LISTEN_FDS", "LISTEN_FDNAMES"} {
		if _, ok := os.LookupEnv(k); ok {
			t.Errorf("%s still set: children would inherit it", k)
		}
	}
}

func TestReadyNotifiesSystemd(t *testing.T) {
	n := newNotifySock(t)
	s := open(env(map[string]string{"NOTIFY_SOCKET": n.path}), 42, nil)
	if err := s.Ready(); err != nil {
		t.Fatal(err)
	}
	if msg, files := n.recv(); msg != "READY=1" || len(files) != 0 {
		t.Fatalf("message %q with %d files", msg, len(files))
	}
	if err := s.Stopping(); err != nil {
		t.Fatal(err)
	}
	if msg, _ := n.recv(); msg != "STOPPING=1" {
		t.Fatalf("message %q", msg)
	}
}

func TestReadyOutsideSystemd(t *testing.T) {
	s := open(env(nil), 42, nil)
	if err := s.Ready(); err != nil {
		t.Fatal(err)
	}
	if err := s.Stopping(); err != nil {
		t.Fatal(err)
	}
}
