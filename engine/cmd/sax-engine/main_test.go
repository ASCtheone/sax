package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

func TestEngineIDIsStable(t *testing.T) {
	root := t.TempDir()
	a, err := engineID(root)
	if err != nil || len(a) != 32 {
		t.Fatalf("engineID = %q %v", a, err)
	}
	b, err := engineID(root)
	if err != nil || b != a {
		t.Fatalf("second engineID = %q %v, want %q", b, err, a)
	}
}

func TestListenUnix(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "saxeng")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	p := filepath.Join(dir, "sub", "engine.sock")
	ln, err := listenUnix(p, "")
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil || fi.Mode().Perm() != 0o660 {
		t.Fatalf("socket mode = %v %v", fi.Mode().Perm(), err)
	}
	ln.Close()
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := listenUnix(p, ""); err == nil {
		t.Fatal("regular file at socket path was replaced")
	}
}

// --group gives the socket to a group whose members may use the engine; a
// group that doesn't exist leaves it to the owner.
func TestListenUnixGroup(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "saxeng")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	g, err := user.LookupGroupId(strconv.Itoa(os.Getgid()))
	if err != nil {
		t.Skip(err)
	}
	p := filepath.Join(dir, "engine.sock")
	ln, err := listenUnix(p, g.Name)
	if err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(p)
	if gid := fi.Sys().(*syscall.Stat_t).Gid; int(gid) != os.Getgid() {
		t.Fatalf("socket gid %d, want %d", gid, os.Getgid())
	}
	ln.Close()
	ln, err = listenUnix(p, "sax-no-such-group")
	if err != nil {
		t.Fatalf("missing group: %v", err)
	}
	ln.Close()
}

func TestHostResolvConf(t *testing.T) {
	d := t.TempDir()
	stub, real := filepath.Join(d, "stub"), filepath.Join(d, "real")
	_ = os.WriteFile(stub, []byte("nameserver 127.0.0.53\n"), 0o644)
	_ = os.WriteFile(real, []byte("nameserver 10.0.0.2\n"), 0o644)
	if got := string(hostResolvConf(stub, real)); got != "nameserver 10.0.0.2\n" {
		t.Fatalf("stub fallback = %q", got)
	}
	if got := string(hostResolvConf(real, stub)); got != "nameserver 10.0.0.2\n" {
		t.Fatalf("primary = %q", got)
	}
	if got := string(hostResolvConf(stub, filepath.Join(d, "missing"))); got != "nameserver 127.0.0.53\n" {
		t.Fatalf("no alternative = %q", got)
	}
}

// streamer streams /stream until Close and answers /slow after a delay.
type streamer struct {
	closing  chan struct{}
	started  chan struct{}
	slowDone chan error
}

func (s *streamer) Close() { close(s.closing) }

func (s *streamer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(200)
	w.(http.Flusher).Flush()
	if r.URL.Path == "/slow" {
		s.started <- struct{}{}
		time.Sleep(300 * time.Millisecond)
		s.slowDone <- r.Context().Err() // a normal request is not cancelled
		return
	}
	s.started <- struct{}{}
	select {
	case <-s.closing:
	case <-r.Context().Done():
	}
}

func TestShutdownEndsStreams(t *testing.T) {
	h := &streamer{closing: make(chan struct{}), started: make(chan struct{}, 2), slowDone: make(chan error, 1)}
	srv := newHTTPServer(h)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	for _, path := range []string{"/stream", "/slow"} {
		go func() {
			if resp, err := http.Get("http://" + ln.Addr().String() + path); err == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
		}()
	}
	<-h.started
	<-h.started
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown = %v after %v", err, time.Since(start))
	}
	if err := <-h.slowDone; err != nil {
		t.Fatalf("an in-flight request was cancelled: %v", err)
	}
}
