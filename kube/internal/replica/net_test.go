package replica

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"

	"github.com/asc/sax/kube/internal/store"
)

// memNet is an in-process network between replicas: each server's
// messages go through its own queue, and a server can be cut off.
type memNet struct {
	mu    sync.Mutex
	nodes map[uint64]*Replica
	cut   map[uint64]bool
}

func newNet() *memNet { return &memNet{nodes: map[uint64]*Replica{}, cut: map[uint64]bool{}} }

type memTransport struct {
	net  *memNet
	from uint64
	q    chan *pb.Message
}

func (n *memNet) transport(from uint64) *memTransport {
	t := &memTransport{net: n, from: from, q: make(chan *pb.Message, 4096)}
	go t.deliver()
	return t
}

func (t *memTransport) Send(msgs []*pb.Message) {
	for _, m := range msgs {
		select {
		case t.q <- proto.Clone(m).(*pb.Message):
		default: // a full queue drops, as a network would
		}
	}
}

func (t *memTransport) SetPeers(map[uint64]Member) {}

func (t *memTransport) deliver() {
	for m := range t.q {
		t.net.mu.Lock()
		to, from := t.net.nodes[m.GetTo()], t.net.nodes[t.from]
		down := t.net.cut[m.GetTo()] || t.net.cut[t.from]
		t.net.mu.Unlock()
		if to == nil || down {
			if from != nil && m.GetType() == pb.MsgSnap {
				from.ReportSnapshot(m.GetTo(), true)
			}
			continue
		}
		_ = to.Step(context.Background(), m)
		if m.GetType() == pb.MsgSnap {
			from.ReportSnapshot(m.GetTo(), false)
		}
	}
}

func (n *memNet) set(id uint64, r *Replica) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if r == nil {
		delete(n.nodes, id)
		return
	}
	n.nodes[id] = r
}

func (n *memNet) partition(id uint64, cut bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.cut[id] = cut
}

// server is a test server: its directory, store and replica.
type server struct {
	id  uint64
	dir string
	st  *store.Store
	r   *Replica
}

func testConfig(id uint64, dir string, st *store.Store, t Transport) Config {
	return Config{ID: id, Dir: dir, Store: st, Transport: t, Tick: 10 * time.Millisecond,
		Timeout: 3 * time.Second}
}

// start runs server id in dir (new or not) on the network.
func (n *memNet) start(t *testing.T, id uint64, dir string, boot []Member, tune func(*Config)) *server {
	t.Helper()
	st, err := store.Open(filepath.Join(dir, "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := testConfig(id, dir, st, n.transport(id))
	cfg.Bootstrap = boot
	cfg.Logf = t.Logf
	if tune != nil {
		tune(&cfg)
	}
	r, err := Start(cfg)
	if err != nil {
		t.Fatal(err)
	}
	n.set(id, r)
	s := &server{id: id, dir: dir, st: st, r: r}
	t.Cleanup(func() { s.stop(n) })
	return s
}

func (s *server) stop(n *memNet) {
	n.set(s.id, nil)
	s.r.Stop()
	s.st.Close()
}

func members(ids ...uint64) []Member {
	out := make([]Member, 0, len(ids))
	for _, id := range ids {
		out = append(out, Member{ID: id, URL: fmt.Sprintf("https://s%d:6443", id)})
	}
	return out
}

// cluster starts servers 1..n as a new cluster and waits for a leader.
func cluster(t *testing.T, n int, tune func(*Config)) (*memNet, []*server) {
	t.Helper()
	net := newNet()
	ids := make([]uint64, n)
	for i := range ids {
		ids[i] = uint64(i + 1)
	}
	boot := members(ids...)
	servers := make([]*server, n)
	for i, id := range ids {
		servers[i] = net.start(t, id, t.TempDir(), boot, tune)
	}
	leader(t, servers)
	return net, servers
}

// leader waits until the servers agree on a leader among them, and
// returns it.
func leader(t *testing.T, servers []*server) *server {
	t.Helper()
	var found *server
	eventually(t, func() error {
		lead := servers[0].r.Leader()
		for _, s := range servers {
			if s.r.Leader() != lead {
				return fmt.Errorf("server %d sees leader %d, server %d sees %d", s.id, s.r.Leader(), servers[0].id, lead)
			}
		}
		for _, s := range servers {
			if s.id == lead {
				found = s
				return nil
			}
		}
		return fmt.Errorf("no leader among them (%d)", lead)
	})
	return found
}

func eventually(t *testing.T, f func() error) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		err := f()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
