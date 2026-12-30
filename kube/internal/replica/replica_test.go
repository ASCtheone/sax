package replica

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/asc/sax/kube/internal/store"
)

func TestReplicatedWrites(t *testing.T) {
	_, servers := cluster(t, 3, nil)
	for i, s := range servers { // any server takes writes
		kv, err := s.r.Create(fmt.Sprintf("/k%d", i), []byte{byte(i)})
		if err != nil || kv.ModRevision != int64(i+1) {
			t.Fatalf("create on %d = %+v %v", s.id, kv, err)
		}
	}
	if _, err := servers[1].r.Create("/k0", nil); !errors.Is(err, store.ErrExists) {
		t.Fatalf("duplicate create: %v", err)
	}
	if _, err := servers[2].r.Update("/k0", []byte("x"), 99); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale update: %v", err)
	}
	if _, err := servers[0].r.Delete("/k1", 0); err != nil {
		t.Fatal(err)
	}
	for _, s := range servers { // reads see every write at once
		kv, err := s.r.Get("/k2")
		if err != nil || kv.ModRevision != 3 {
			t.Fatalf("get on %d = %+v %v", s.id, kv, err)
		}
		l, err := s.r.List("/", store.ListOptions{})
		if err != nil || len(l.Items) != 2 || l.Revision != 4 {
			t.Fatalf("list on %d = %+v %v", s.id, l, err)
		}
		if rev, _ := s.r.Revision(); rev != 4 {
			t.Fatalf("revision on %d = %d", s.id, rev)
		}
	}
	if err := servers[1].r.Compact(3); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() error {
		for _, s := range servers {
			if c, _ := s.r.CompactRevision(); c != 3 {
				return fmt.Errorf("server %d compacted to %d", s.id, c)
			}
		}
		return nil
	})
	if got := len(servers[2].r.Members()); got != 3 {
		t.Fatalf("members = %d", got)
	}
}

func TestFollowerWatch(t *testing.T) {
	_, servers := cluster(t, 3, nil)
	lead := leader(t, servers)
	var follower *server
	for _, s := range servers {
		if s != lead {
			follower = s
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := follower.r.Watch(ctx, "/pods/", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lead.r.Create("/pods/a", []byte("a")); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-ch:
		if ev.Type != store.Added || ev.KV.Key != "/pods/a" {
			t.Fatalf("event = %+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
	}
}

func TestFailover(t *testing.T) {
	net, servers := cluster(t, 3, nil)
	if _, err := servers[0].r.Create("/a", nil); err != nil {
		t.Fatal(err)
	}
	old := leader(t, servers)
	net.partition(old.id, true)
	var rest []*server
	for _, s := range servers {
		if s != old {
			rest = append(rest, s)
		}
	}
	lead := leader(t, rest)
	if lead == old {
		t.Fatal("the cut-off leader still leads")
	}
	eventually(t, func() error { // the old leader drops out of reach
		if got := len(lead.r.Reachable()); got != 2 {
			return fmt.Errorf("reachable: %d", got)
		}
		return nil
	})
	eventually(t, func() error { // once it steps down, it cannot tell
		if got := len(old.r.Reachable()); got != 3 {
			return fmt.Errorf("the cut-off server's reachable = %d, want every member", got)
		}
		return nil
	})
	if _, err := rest[0].r.Create("/b", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := old.r.Create("/c", nil); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("write on a cut-off server: %v", err)
	}
	net.partition(old.id, false)
	eventually(t, func() error {
		kv, err := old.r.Get("/b")
		if err != nil {
			return err
		}
		if kv.ModRevision != 2 {
			return fmt.Errorf("/b at %d", kv.ModRevision)
		}
		return nil
	})
}

func TestNoQuorum(t *testing.T) {
	net, servers := cluster(t, 3, func(c *Config) { c.Timeout = 300 * time.Millisecond })
	net.partition(2, true)
	net.partition(3, true)
	if _, err := servers[0].r.Create("/a", nil); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("write without quorum: %v", err)
	}
	if _, err := servers[0].r.Get("/a"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("read without quorum: %v", err)
	}
	if _, err := servers[0].r.List("/", store.ListOptions{}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("list without quorum: %v", err)
	}
	if err := servers[0].r.Ready(100 * time.Millisecond); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("ready without quorum: %v", err)
	}
	if err := servers[1].r.Ready(time.Second); err == nil {
		t.Fatal("a cut-off server is ready")
	}
}

func TestRestart(t *testing.T) {
	net, servers := cluster(t, 3, nil)
	for i := 0; i < 5; i++ {
		if _, err := servers[i%3].r.Create(fmt.Sprintf("/k%d", i), nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range servers {
		s.stop(net)
	}
	again := make([]*server, len(servers))
	for i, s := range servers { // restarted servers need no bootstrap
		again[i] = net.start(t, s.id, s.dir, nil, nil)
	}
	leader(t, again)
	kv, err := again[2].r.Create("/k5", nil)
	if err != nil || kv.ModRevision != 6 {
		t.Fatalf("create after a restart = %+v %v (replayed writes must not apply twice)", kv, err)
	}
	if got := len(again[0].r.Members()); got != 3 {
		t.Fatalf("members after a restart = %d", got)
	}
	// a membership change, then a restart: nothing after it but Raft's
	if err := again[0].r.AddMember(context.Background(), members(4)[0]); err != nil {
		t.Fatal(err)
	}
	for _, s := range again {
		s.stop(net)
	}
	for _, s := range again {
		net.start(t, s.id, s.dir, nil, nil)
	}
}

func TestJoinFromSnapshot(t *testing.T) {
	small := func(c *Config) { c.SnapshotEvery, c.SnapshotKeep = 5, 2 }
	net, servers := cluster(t, 3, small)
	for i := 0; i < 20; i++ {
		if _, err := servers[0].r.Create(fmt.Sprintf("/k%02d", i), nil); err != nil {
			t.Fatal(err)
		}
	}
	m := members(4)[0]
	if err := servers[1].r.AddMember(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	joined := net.start(t, 4, t.TempDir(), nil, func(c *Config) { small(c); c.Join = append(members(1, 2, 3), m) })
	eventually(t, func() error {
		rev, _ := joined.st.Revision()
		if got := len(joined.r.Members()); rev != 20 || got != 4 {
			return fmt.Errorf("joined at revision %d with %d members", rev, got)
		}
		return nil
	})
	kv, err := joined.r.Create("/after", nil)
	if err != nil || kv.ModRevision != 21 {
		t.Fatalf("write on the joined server = %+v %v", kv, err)
	}
	if err := servers[0].r.RemoveMember(context.Background(), 4); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() error {
		if _, err := joined.r.Create("/gone", nil); !errors.Is(err, ErrRemoved) {
			return fmt.Errorf("write on a removed server: %v", err)
		}
		return nil
	})
	if err := servers[0].r.AddMember(context.Background(), Member{}); err == nil {
		t.Fatal("added a member without an id")
	}
}

func TestSingleServer(t *testing.T) {
	_, servers := cluster(t, 1, nil)
	if _, err := servers[0].r.Create("/a", []byte("1")); err != nil {
		t.Fatal(err)
	}
	if kv, err := servers[0].r.Get("/a"); err != nil || string(kv.Value) != "1" {
		t.Fatalf("get = %+v %v", kv, err)
	}
	if err := servers[0].r.Ready(time.Second); err != nil {
		t.Fatalf("ready: %v", err)
	}
	if !servers[0].r.IsLeader() || servers[0].r.ID() != 1 {
		t.Fatal("a single server leads itself")
	}
}

func TestStartErrors(t *testing.T) {
	if _, err := Start(Config{}); err == nil {
		t.Fatal("started without an id")
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := Start(Config{ID: 1, Dir: t.TempDir(), Store: st, Transport: newNet().transport(1)}); err == nil {
		t.Fatal("a new server started with neither Bootstrap nor Join")
	}
}
