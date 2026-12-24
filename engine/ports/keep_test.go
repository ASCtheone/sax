package ports

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"
)

// memKeeper is systemd's store in memory: Keep holds a duplicate, as the
// real store does once the descriptor is sent.
type memKeeper struct {
	mu      sync.Mutex
	files   map[string]*os.File
	removed []string
	keepErr error
}

func newMemKeeper() *memKeeper { return &memKeeper{files: map[string]*os.File{}} }

func (k *memKeeper) Take(name string) *os.File {
	k.mu.Lock()
	defer k.mu.Unlock()
	f := k.files[name]
	if f == nil {
		return nil
	}
	fd, err := dupFD(f) // the store keeps its own
	if err != nil {
		return nil
	}
	return os.NewFile(uintptr(fd), name)
}

func (k *memKeeper) Keep(name string, f *os.File) error {
	if k.keepErr != nil {
		return k.keepErr
	}
	fd, err := dupFD(f)
	if err != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.files[name] = os.NewFile(uintptr(fd), name)
	return nil
}

func (k *memKeeper) Remove(name string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if f := k.files[name]; f != nil {
		f.Close()
	}
	delete(k.files, name)
	k.removed = append(k.removed, name)
	return nil
}

func (k *memKeeper) names() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	var out []string
	for n := range k.files {
		out = append(out, n)
	}
	return out
}

func (k *memKeeper) closeAll() {
	for _, n := range k.names() {
		_ = k.Remove(n)
	}
}

// dupFD duplicates f's descriptor without f.Fd, which would make the
// shared socket blocking.
func dupFD(f *os.File) (int, error) {
	rc, err := f.SyscallConn()
	if err != nil {
		return -1, err
	}
	fd, derr := -1, error(nil)
	if err := rc.Control(func(x uintptr) { fd, derr = syscall.Dup(int(x)) }); err != nil {
		return -1, err
	}
	return fd, derr
}

// crash drops p's listeners as a dying process would, without unpublishing.
func crash(p *Proxy) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, ps := range p.byCtr {
		for _, d := range ps {
			d.close()
		}
	}
}

func TestKeptPortQueuesAcrossARestart(t *testing.T) {
	k := newMemKeeper()
	defer k.closeAll()
	target := echoServer(t)
	port := freePort(t)
	bs := []Binding{{HostIP: "127.0.0.1", HostPortLow: port, HostPortHigh: port, ContainerPort: target.Port()}}

	first := NewWithKeeper(Loopback, k)
	if _, err := first.Publish("c1", target.Addr(), bs); err != nil {
		t.Fatal(err)
	}
	if got := ask(t, port); got != "echo: hi\n" {
		t.Fatalf("before the restart: %q", got)
	}
	crash(first)

	// The engine is down: the kept socket still accepts into its backlog.
	c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(int(port)), 2*time.Second)
	if err != nil {
		t.Fatalf("connect while the engine is down: %v", err)
	}
	defer c.Close()
	fmt.Fprintln(c, "queued")

	second := NewWithKeeper(Loopback, k)
	if _, err := second.Publish("c1", target.Addr(), bs); err != nil {
		t.Fatalf("publish after the restart: %v", err)
	}
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil || line != "echo: queued\n" {
		t.Fatalf("queued connection: %q, %v", line, err)
	}
	second.Unpublish("c1")
	if len(k.names()) != 0 {
		t.Fatalf("still kept after unpublish: %v", k.names())
	}
}

func TestFailedPublishForgetsWhatItKept(t *testing.T) {
	k := newMemKeeper()
	defer k.closeAll()
	target := echoServer(t)
	free, busy := freePort(t), freePort(t)
	hold, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(int(busy)))
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Close()
	p := NewWithKeeper(Loopback, k)
	_, err = p.Publish("c1", target.Addr(), []Binding{
		{HostPortLow: free, HostPortHigh: free, ContainerPort: 1},
		{HostPortLow: busy, HostPortHigh: busy, ContainerPort: 2},
	})
	if err == nil {
		t.Fatal("published onto a busy port")
	}
	if len(k.names()) != 0 {
		t.Fatalf("kept after a failed publish: %v", k.names())
	}
}

func TestKeepFailureStillPublishes(t *testing.T) {
	k := newMemKeeper()
	k.keepErr = errors.New("no store")
	target := echoServer(t)
	port := freePort(t)
	p := NewWithKeeper(Loopback, k)
	if _, err := p.Publish("c1", target.Addr(), []Binding{{HostPortLow: port, HostPortHigh: port, ContainerPort: target.Port()}}); err != nil {
		t.Fatal(err)
	}
	defer p.Unpublish("c1")
	if got := ask(t, port); got != "echo: hi\n" {
		t.Fatalf("got %q", got)
	}
}

func TestKeptSocketOnAnotherPortIsReplaced(t *testing.T) {
	k := newMemKeeper()
	defer k.closeAll()
	target := echoServer(t)
	want, other := freePort(t), freePort(t)
	stray, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(int(other)))
	if err != nil {
		t.Fatal(err)
	}
	f, _ := stray.(*net.TCPListener).File()
	stray.Close()
	name := keepName("0.0.0.0:" + strconv.Itoa(int(want)))
	if err := k.Keep(name, f); err != nil {
		t.Fatal(err)
	}
	f.Close()
	p := NewWithKeeper(Loopback, k)
	ms, err := p.Publish("c1", target.Addr(), []Binding{{HostPortLow: want, HostPortHigh: want, ContainerPort: target.Port()}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Unpublish("c1")
	if ms[0].HostPort != want || ask(t, want) != "echo: hi\n" {
		t.Fatalf("mapping %+v", ms)
	}
}

func TestKeepName(t *testing.T) {
	if got := keepName("0.0.0.0:8080"); got != "port-tcp-0.0.0.0-8080" {
		t.Fatalf("keepName = %q", got)
	}
}
