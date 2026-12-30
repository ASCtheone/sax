// Package replica replicates sax k's store across control-plane servers
// with Raft (etcd's raft library). Every write is proposed to the Raft
// log; once committed, each server applies it to its own store, in log
// order, so all stores go through the same revisions. Reads are
// linearizable (Raft's ReadIndex), watches local.
package replica

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"go.etcd.io/raft/v3"
	pb "go.etcd.io/raft/v3/raftpb"

	"github.com/asc/sax/kube/internal/store"
)

// Errors, for errors.Is.
var (
	ErrStopped     = errors.New("replica stopped")
	ErrUnavailable = errors.New("no quorum: the write or read timed out")
	ErrRemoved     = errors.New("this server was removed from the cluster")
)

// Transport carries Raft messages between the servers.
type Transport interface {
	// Send queues messages for their recipients; it must not block.
	Send(msgs []*pb.Message)
	// SetPeers is the servers to send to (this one included or not).
	SetPeers(members map[uint64]Member)
}

// Config sets up a replica.
type Config struct {
	// ID is this server's Raft id (non-zero, unique in the cluster).
	ID uint64
	// Dir holds the Raft log (raft.db).
	Dir string
	// Store is this server's store, which the replica writes.
	Store *store.Store
	// Bootstrap, for a server that never ran, starts a new cluster with
	// these members (this one among them).
	Bootstrap []Member
	// Join, for a server that never ran and that a running cluster has
	// just added (AddMember), is that cluster's members, this one among
	// them: whom to answer until the leader's snapshot brings the list.
	Join      []Member
	Transport Transport
	// Tick is Raft's clock (default 100ms); an election takes 10 ticks
	// without a leader, a heartbeat goes out every tick.
	Tick time.Duration
	// SnapshotEvery is how many applied entries between snapshots
	// (default 10000); SnapshotKeep how many entries a snapshot keeps
	// behind it for slow followers (default 5000).
	SnapshotEvery, SnapshotKeep uint64
	// Timeout bounds a write or a read waiting for the cluster (default 7s).
	Timeout time.Duration
	Logf    func(format string, args ...any)
}

func (c *Config) defaults() {
	if c.Tick == 0 {
		c.Tick = 100 * time.Millisecond
	}
	if c.SnapshotEvery == 0 {
		c.SnapshotEvery = 10000
	}
	if c.SnapshotKeep == 0 {
		c.SnapshotKeep = 5000
	}
	if c.Timeout == 0 {
		c.Timeout = 7 * time.Second
	}
	if c.Logf == nil {
		c.Logf = func(string, ...any) {}
	}
}

// Replica is one server's part of the replicated store. Its methods are
// safe for concurrent use.
type Replica struct {
	cfg  Config
	st   *store.Store
	log  *logDB
	ms   *raft.MemoryStorage
	node raft.Node

	mu        sync.Mutex
	seq       uint64
	waiting   map[uint64]chan result // proposals, by sequence
	reads     map[uint64]chan uint64 // read indexes, by sequence
	applied   uint64
	appliedCh chan struct{} // closed, and replaced, as entries apply
	members   map[uint64]Member
	confState *pb.ConfState
	snapIndex uint64
	snapNow   bool // snapshot at the next chance: a server was added
	lead      uint64
	leadCh    chan struct{} // closed, and replaced, as the leader changes
	removed   bool
	err       error // the loop's failure

	stop chan struct{}
	done chan struct{}
}

type result struct {
	kv  store.KeyValue
	err error
}

// Start opens the Raft log in cfg.Dir and runs the replica.
func Start(cfg Config) (*Replica, error) {
	cfg.defaults()
	if cfg.ID == 0 || cfg.Store == nil || cfg.Transport == nil {
		return nil, fmt.Errorf("replica: an id, a store and a transport are required")
	}
	l, err := openLog(filepath.Join(cfg.Dir, "raft.db"))
	if err != nil {
		return nil, err
	}
	r := &Replica{cfg: cfg, st: cfg.Store, log: l, ms: raft.NewMemoryStorage(),
		waiting: map[uint64]chan result{}, reads: map[uint64]chan uint64{},
		appliedCh: make(chan struct{}), leadCh: make(chan struct{}), stop: make(chan struct{}), done: make(chan struct{})}
	if err := r.boot(); err != nil {
		l.close()
		return nil, err
	}
	go r.run()
	return r, nil
}

func (r *Replica) raftConfig() *raft.Config {
	return &raft.Config{
		ID: r.cfg.ID, ElectionTick: 10, HeartbeatTick: 1, Storage: r.ms,
		MaxSizePerMsg: 1 << 20, MaxInflightMsgs: 256, MaxUncommittedEntriesSize: 1 << 30,
		CheckQuorum: true, PreVote: true, StepDownOnRemoval: true,
		Applied: r.snapIndex, Logger: raftLogger{r.cfg.Logf},
	}
}

// boot restarts a replica from its log, or starts a new one.
func (r *Replica) boot() error {
	found, err := r.log.load(r.ms)
	if err != nil {
		return err
	}
	if r.members, err = r.log.members(); err != nil {
		return err
	}
	if !found && len(r.cfg.Bootstrap) == 0 {
		if len(r.cfg.Join) == 0 {
			return fmt.Errorf("replica %d: a new server needs Bootstrap or Join", r.cfg.ID)
		}
		r.members = map[uint64]Member{}
		for _, m := range r.cfg.Join {
			r.members[m.ID] = m
		}
		if err := r.log.setMembers(r.members); err != nil {
			return err
		}
	}
	snap, err := r.ms.Snapshot()
	if err != nil {
		return err
	}
	r.snapIndex = snap.GetMetadata().GetIndex()
	if applied, err := r.st.Applied(); err != nil {
		return err
	} else if applied < r.snapIndex {
		return fmt.Errorf("replica %d: the store is at log index %d, behind the Raft snapshot at %d: restore it from a backup or rejoin", r.cfg.ID, applied, r.snapIndex)
	}
	r.applied = r.snapIndex
	r.confState = snap.GetMetadata().GetConfState()
	if found {
		r.node = raft.RestartNode(r.raftConfig())
	} else {
		peers := make([]raft.Peer, 0, len(r.cfg.Bootstrap))
		for _, m := range r.cfg.Bootstrap {
			peers = append(peers, raft.Peer{ID: m.ID, Context: []byte(m.URL)})
		}
		if len(peers) > 0 {
			r.node = raft.StartNode(r.raftConfig(), peers)
		} else { // a join: starts empty, the leader sends it the state
			r.node = raft.RestartNode(r.raftConfig())
		}
	}
	r.cfg.Transport.SetPeers(r.members)
	return nil
}

// Stop ends the replica and closes its Raft log; the store stays open.
func (r *Replica) Stop() {
	select {
	case <-r.stop:
	default:
		close(r.stop)
	}
	<-r.done
}

// Step hands a message from a peer to Raft.
func (r *Replica) Step(ctx context.Context, m *pb.Message) error {
	return r.node.Step(ctx, m)
}

// ReportUnreachable and ReportSnapshot tell Raft how sends went.
func (r *Replica) ReportUnreachable(id uint64) { r.node.ReportUnreachable(id) }

func (r *Replica) ReportSnapshot(id uint64, failed bool) {
	st := raft.SnapshotFinish
	if failed {
		st = raft.SnapshotFailure
	}
	r.node.ReportSnapshot(id, st)
}

// Leader is the current leader's id (0 if none known).
func (r *Replica) Leader() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lead
}

// IsLeader is whether this server leads.
func (r *Replica) IsLeader() bool { return r.Leader() == r.cfg.ID }

// ID is this server's Raft id.
func (r *Replica) ID() uint64 { return r.cfg.ID }

// Members are the cluster's servers.
func (r *Replica) Members() []Member {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Member, 0, len(r.members))
	for _, m := range r.members {
		out = append(out, m)
	}
	return out
}

// Campaign makes this server try to become leader at once (tests, and a
// single-server cluster's first start).
func (r *Replica) Campaign(ctx context.Context) error { return r.node.Campaign(ctx) }

func (r *Replica) next() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	return r.seq
}

func (r *Replica) failed() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.err != nil:
		return r.err
	case r.removed:
		return ErrRemoved
	}
	return nil
}
