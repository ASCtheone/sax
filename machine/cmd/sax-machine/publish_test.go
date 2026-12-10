//go:build darwin

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asc/sax/machine/proto"
)

// engineGuest plays the guest: engineSock reaches a fake engine, a TCP
// port reaches an echo server that names the port it was asked for.
type engineGuest struct {
	engine string // unix socket of the fake engine
	echo   string // tcp address of the echo server
}

func (g engineGuest) dialGuest() (net.Conn, error) {
	host, guest := net.Pipe()
	go func() {
		defer guest.Close()
		typ, b, err := proto.Read(guest)
		if err != nil || typ != proto.TypeConnect {
			return
		}
		var req proto.Connect
		_ = json.Unmarshal(b, &req)
		network, addr := "tcp", g.echo
		if req.Path != "" {
			if req.Path != engineSock {
				_ = proto.Write(guest, proto.TypeError, []byte("bad path"))
				return
			}
			network, addr = "unix", g.engine
		}
		c, err := net.Dial(network, addr)
		if err != nil {
			_ = proto.Write(guest, proto.TypeError, []byte(err.Error()))
			return
		}
		defer c.Close()
		_ = proto.Write(guest, proto.TypeOutput, []byte("ok"))
		if req.Path == "" {
			fmt.Fprintf(c, "port %d\n", req.Port)
		}
		splice(guest, c)
	}()
	return host, nil
}

// fakeEngine streams the snapshots pushed to it, one per line.
type fakeEngine struct {
	mu    sync.Mutex
	snaps chan []published
	conns int
}

func (e *fakeEngine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/sax/ports" || r.URL.Query().Get("watch") != "1" {
		http.NotFound(w, r)
		return
	}
	e.mu.Lock()
	e.conns++
	snaps := e.snaps
	e.mu.Unlock()
	w.WriteHeader(200)
	enc := json.NewEncoder(w)
	for {
		select {
		case ps, ok := <-snaps:
			if !ok {
				return // the engine went away
			}
			_ = enc.Encode(portSnapshot{Ports: ps})
			w.(http.Flusher).Flush()
		case <-r.Context().Done():
			return
		}
	}
}

func echoServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				r := bufio.NewReader(c)
				first, _ := r.ReadString('\n') // "port N" from the fake guest
				line, _ := r.ReadString('\n')
				fmt.Fprintf(c, "%s%s", first, line)
			}()
		}
	}()
	return ln.Addr().String()
}

func freeMacPort(t *testing.T) uint16 {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return uint16(ln.Addr().(*net.TCPAddr).Port)
}

func waitAddrs(t *testing.T, pm *portMirror, want ...string) {
	t.Helper()
	sort.Strings(want)
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := pm.addrs()
		sort.Strings(got)
		if fmt.Sprint(got) == fmt.Sprint(want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("listeners = %v, want %v", got, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestPortMirror(t *testing.T) {
	dir := shortTempDir(t)
	sock := filepath.Join(dir, "engine.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	eng := &fakeEngine{snaps: make(chan []published)}
	srv := &http.Server{Handler: eng}
	go srv.Serve(ln)
	defer srv.Close()

	pm := newPortMirror(engineGuest{engine: sock, echo: echoServer(t)}, log.New(io.Discard, "", 0))
	var mu sync.Mutex
	var asked []string
	pm.listen = func(network, addr string) (net.Listener, error) { // never bind 0.0.0.0 in tests
		mu.Lock()
		asked = append(asked, addr)
		mu.Unlock()
		_, port, _ := net.SplitHostPort(addr)
		return net.Listen(network, "127.0.0.1:"+port)
	}
	pm.retry = 10 * time.Millisecond
	pm.start()
	defer pm.stop()

	a, b := freeMacPort(t), freeMacPort(t)
	eng.snaps <- []published{{HostIP: "0.0.0.0", HostPort: a}, {HostIP: "127.0.0.1", HostPort: b}}
	addrA, addrB := net.JoinHostPort("0.0.0.0", strconv.Itoa(int(a))), net.JoinHostPort("127.0.0.1", strconv.Itoa(int(b)))
	waitAddrs(t, pm, addrA, addrB)
	c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(int(a)))
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(c, "hi")
	r := bufio.NewReader(c)
	first, _ := r.ReadString('\n')
	second, _ := r.ReadString('\n')
	c.Close()
	if first != fmt.Sprintf("port %d\n", a) || second != "hi\n" {
		t.Fatalf("forwarded = %q %q", first, second)
	}
	// unpublish one
	eng.snaps <- []published{{HostIP: "127.0.0.1", HostPort: b}}
	waitAddrs(t, pm, addrB)
	// the engine restarts: listeners stay, then follow the new stream
	close(eng.snaps)
	eng.mu.Lock()
	eng.snaps = make(chan []published)
	snaps := eng.snaps
	eng.mu.Unlock()
	snaps <- nil
	waitAddrs(t, pm)
	eng.mu.Lock()
	conns := eng.conns
	eng.mu.Unlock()
	if conns < 2 {
		t.Fatalf("reconnects = %d", eng.conns)
	}
	mu.Lock()
	defer mu.Unlock()
	if asked[0] != addrA && asked[1] != addrA {
		t.Fatalf("asked to listen on %v", asked)
	}
}

func TestPortMirrorRetriesBinds(t *testing.T) {
	dir := shortTempDir(t)
	sock := filepath.Join(dir, "engine.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	eng := &fakeEngine{snaps: make(chan []published)}
	srv := &http.Server{Handler: eng}
	go srv.Serve(ln)
	defer srv.Close()
	var logs []string
	var mu sync.Mutex
	logger := log.New(writerFunc(func(b []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		logs = append(logs, string(b))
		return len(b), nil
	}), "", 0)
	pm := newPortMirror(engineGuest{engine: sock, echo: echoServer(t)}, logger)
	fails := 3
	pm.listen = func(network, addr string) (net.Listener, error) {
		mu.Lock()
		defer mu.Unlock()
		if fails > 0 {
			fails--
			return nil, fmt.Errorf("address already in use")
		}
		_, port, _ := net.SplitHostPort(addr)
		return net.Listen(network, "127.0.0.1:"+port)
	}
	pm.retry = 10 * time.Millisecond
	pm.start()
	p := freeMacPort(t)
	eng.snaps <- []published{{HostIP: "127.0.0.1", HostPort: p}}
	waitAddrs(t, pm, net.JoinHostPort("127.0.0.1", strconv.Itoa(int(p))))
	pm.stop()
	waitAddrs(t, pm)
	mu.Lock()
	defer mu.Unlock()
	n := 0
	for _, l := range logs {
		if strings.Contains(l, "listen") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("bind failure logged %d times: %q", n, logs)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }
