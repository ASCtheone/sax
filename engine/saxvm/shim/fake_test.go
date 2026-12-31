package shim

import (
	"context"
	"errors"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	cgstats "github.com/containerd/cgroups/v3/cgroup2/stats"
	taskAPI "github.com/containerd/containerd/api/runtime/task/v3"
	"github.com/containerd/containerd/v2/core/events"
	specs "github.com/opencontainers/runtime-spec/specs-go"

	"github.com/asc/sax/engine/saxvm/plan"
	"github.com/asc/sax/engine/saxvm/proto"
)

// fakeGuest is a VM whose agent runs a few canned commands:
//
//	echo WORDS   prints WORDS, exits 0
//	exit N       exits N
//	cat          echoes stdin until EOF
//	sleep        waits for a signal, exits 128+signal
//	fail         refuses to start
type fakeGuest struct {
	mu       sync.Mutex
	done     chan struct{}
	shutdown int
	killed   int
	oom      chan struct{}
	pauses   int
	resumes  int
	pauseErr error
	resized  []*specs.LinuxResources
	dialErr  error
	signals  []int32
	reqs     []proto.Request
}

// requests are the process requests the guest got.
func (g *fakeGuest) requests() []proto.Request {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]proto.Request(nil), g.reqs...)
}

func newFakeGuest() *fakeGuest {
	return &fakeGuest{done: make(chan struct{}), oom: make(chan struct{}, 1)}
}

func (g *fakeGuest) Pid() int                           { return 4242 }
func (g *fakeGuest) Kill()                              { g.mu.Lock(); g.killed++; g.mu.Unlock(); g.die() }
func (g *fakeGuest) Done() <-chan struct{}              { return g.done }
func (g *fakeGuest) Stats(context.Context) (any, error) { return &cgstats.Metrics{}, nil }
func (g *fakeGuest) OOM() <-chan struct{}               { return g.oom }
func (g *fakeGuest) Pause(context.Context) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pauses++
	return g.pauseErr
}
func (g *fakeGuest) Resume(context.Context) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.resumes++
	return g.pauseErr
}
func (g *fakeGuest) Resize(_ context.Context, res *specs.LinuxResources) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.resized = append(g.resized, res)
	return nil
}
func (g *fakeGuest) Shutdown(context.Context) error {
	g.mu.Lock()
	g.shutdown++
	g.mu.Unlock()
	g.die()
	return nil
}
func (g *fakeGuest) die() {
	g.mu.Lock()
	defer g.mu.Unlock()
	select {
	case <-g.done:
	default:
		close(g.done)
	}
}
func (g *fakeGuest) Dial(context.Context) (net.Conn, error) {
	if g.dialErr != nil {
		return nil, g.dialErr
	}
	host, guest := net.Pipe()
	go g.serve(guest)
	return host, nil
}

func (g *fakeGuest) serve(c net.Conn) {
	defer c.Close()
	typ, b, err := proto.ReadFrame(c)
	if err != nil || typ != proto.TypeRequest {
		return
	}
	var req proto.Request
	_ = proto.DecodeJSON(b, &req)
	g.mu.Lock()
	g.reqs = append(g.reqs, req)
	g.mu.Unlock()
	if req.Args[0] == "fail" {
		_ = proto.WriteFrame(c, proto.TypeError, []byte("exec: fail: not found"))
		return
	}
	_ = proto.WriteCode(c, proto.TypeOK, 7)
	var wmu sync.Mutex
	send := func(typ byte, b []byte) { wmu.Lock(); defer wmu.Unlock(); _ = proto.WriteFrame(c, typ, b) }
	code := func(n int32) []byte { return []byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)} }
	switch req.Args[0] {
	case "echo":
		send(proto.TypeStdout, []byte(strings.Join(req.Args[1:], " ")+"\n"))
		send(proto.TypeExit, code(0))
	case "oom":
		send(proto.TypeExit, proto.ExitBytes(137, 2))
	case "exit":
		n, _ := strconv.Atoi(req.Args[1])
		send(proto.TypeStderr, []byte("bye\n"))
		send(proto.TypeExit, code(int32(n)))
	case "cat", "sleep":
		for {
			typ, b, err := proto.ReadFrame(c)
			if err != nil {
				return // the VM died: no exit frame
			}
			switch {
			case typ == proto.TypeStdin && len(b) > 0:
				send(proto.TypeStdout, b)
			case typ == proto.TypeStdin && req.Args[0] == "cat":
				send(proto.TypeExit, code(0))
				return
			case typ == proto.TypeSignal:
				n, _ := proto.Code(b)
				g.mu.Lock()
				g.signals = append(g.signals, n)
				g.mu.Unlock()
				if n < 0 {
					n = -n
				}
				send(proto.TypeExit, code(128+n))
				return
			}
		}
	}
}

type fakePub struct {
	mu     sync.Mutex
	topics []string
	got    chan string
}

func newFakePub() *fakePub { return &fakePub{got: make(chan string, 64)} }

func (p *fakePub) Publish(_ context.Context, topic string, _ events.Event) error {
	p.mu.Lock()
	p.topics = append(p.topics, topic)
	p.mu.Unlock()
	p.got <- topic
	return nil
}

func fakeCreator(g *fakeGuest, err error) Creator {
	return func(context.Context, *taskAPI.CreateTaskRequest, plan.Plan, *specs.Spec) (guest, error) {
		if err != nil {
			return nil, err
		}
		return g, nil
	}
}

var errBoom = errors.New("boom")

// shortTemp is a temp dir with a short path: socket paths are limited to
// 104 bytes on macOS.
func shortTemp(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "shim")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}
