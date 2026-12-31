package replica

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"go.etcd.io/raft/v3"
	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"

	"github.com/asc/sax/kube/internal/store"
)

// proposal is a normal log entry's data: a store write, tagged with the
// proposing server and its sequence so that server can answer the caller.
type proposal struct {
	From uint64        `json:"from"`
	Seq  uint64        `json:"seq"`
	Cmd  store.Command `json:"cmd"`
}

func (r *Replica) run() {
	defer close(r.done)
	defer r.log.close()
	defer r.node.Stop()
	t := time.NewTicker(r.cfg.Tick)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			r.node.Tick()
		case rd := <-r.node.Ready():
			if err := r.ready(rd); err != nil {
				r.fail(err)
				return
			}
			r.node.Advance()
		case <-r.stop:
			r.fail(ErrStopped)
			return
		}
	}
}

// fail ends every pending call with err.
func (r *Replica) fail(err error) {
	if !errors.Is(err, ErrStopped) {
		r.cfg.Logf("replica: %v", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err == nil {
		r.err = err
	}
	for seq, ch := range r.waiting {
		ch <- result{err: err}
		delete(r.waiting, seq)
	}
	for seq := range r.reads {
		delete(r.reads, seq) // their callers see r.err
	}
	close(r.appliedCh)
	r.appliedCh = make(chan struct{})
}

// ready handles one Ready, in the order etcd's raft asks for: save,
// send, apply.
func (r *Replica) ready(rd raft.Ready) error {
	if rd.SoftState != nil {
		r.mu.Lock()
		if r.lead != rd.SoftState.Lead {
			r.lead = rd.SoftState.Lead
			close(r.leadCh)
			r.leadCh = make(chan struct{})
		}
		r.mu.Unlock()
	}
	// a snapshot's store goes in before the log records it: a crash
	// between leaves a store ahead of the log, whose replay it skips
	var members map[uint64]Member
	if !raft.IsEmptySnap(rd.Snapshot) {
		var err error
		if members, err = r.replaceStore(rd.Snapshot); err != nil {
			return err
		}
	}
	// a leader sends before it saves: its followers save the entries
	// while it does (Raft allows it; etcd does it). Others must save
	// first: their votes and acknowledgements promise what is on disk.
	lead := r.IsLeader()
	if lead {
		if err := r.send(rd.Messages); err != nil {
			return err
		}
	}
	if err := r.log.save(rd.Snapshot, rd.HardState, rd.Entries); err != nil {
		return err
	}
	if !raft.IsEmptySnap(rd.Snapshot) {
		if err := r.installSnapshot(rd.Snapshot, members); err != nil {
			return err
		}
	}
	if !raft.IsEmptyHardState(rd.HardState) {
		if err := r.ms.SetHardState(rd.HardState); err != nil {
			return err
		}
	}
	if err := r.ms.Append(rd.Entries); err != nil {
		return err
	}
	if !lead {
		if err := r.send(rd.Messages); err != nil {
			return err
		}
	}
	if err := r.applyEntries(rd.CommittedEntries); err != nil {
		return err
	}
	r.readStates(rd.ReadStates)
	return r.maybeSnapshot()
}

// send fills in snapshots' data (this store, as it is now: at or past the
// snapshot's index; entries the receiver then replays it skips) and
// hands the messages to the transport.
func (r *Replica) send(msgs []*pb.Message) error {
	for _, m := range msgs {
		if m.GetType() != pb.MsgSnap {
			continue
		}
		data, err := r.snapshotData()
		if err != nil {
			return err
		}
		snap := proto.Clone(m.GetSnapshot()).(*pb.Snapshot)
		snap.Data = data
		m.Snapshot = snap
	}
	r.cfg.Transport.Send(msgs)
	return nil
}

// snapshotData is the members, then the store: a 4-byte length, the
// members' JSON, the store file.
func (r *Replica) snapshotData() ([]byte, error) {
	r.mu.Lock()
	members, err := json.Marshal(r.members)
	r.mu.Unlock()
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	_ = binary.Write(&b, binary.BigEndian, uint32(len(members)))
	b.Write(members)
	if _, err := r.st.Backup(&b); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// replaceStore puts the store of a snapshot the leader sent in place of
// ours, and returns the snapshot's members.
func (r *Replica) replaceStore(snap *pb.Snapshot) (map[uint64]Member, error) {
	data := snap.GetData()
	if len(data) < 4 {
		return nil, fmt.Errorf("install snapshot: no data")
	}
	n := binary.BigEndian.Uint32(data)
	if uint64(len(data)) < 4+uint64(n) {
		return nil, fmt.Errorf("install snapshot: short data")
	}
	members := map[uint64]Member{}
	if err := json.Unmarshal(data[4:4+n], &members); err != nil {
		return nil, fmt.Errorf("install snapshot: members: %w", err)
	}
	if err := r.st.Replace(bytes.NewReader(data[4+n:])); err != nil {
		return nil, fmt.Errorf("install snapshot: %w", err)
	}
	return members, nil
}

// installSnapshot takes the rest of a snapshot the leader sent, once the
// log has it: Raft's state and the members.
func (r *Replica) installSnapshot(snap *pb.Snapshot, members map[uint64]Member) error {
	if err := r.ms.ApplySnapshot(snap); err != nil {
		return fmt.Errorf("install snapshot: %w", err)
	}
	if err := r.setMembers(members); err != nil {
		return err
	}
	meta := snap.GetMetadata()
	r.mu.Lock()
	r.confState = meta.GetConfState()
	r.snapIndex = meta.GetIndex()
	r.mu.Unlock()
	r.setApplied(meta.GetIndex())
	return nil
}

func (r *Replica) setMembers(ms map[uint64]Member) error {
	if err := r.log.setMembers(ms); err != nil {
		return err
	}
	r.mu.Lock()
	r.members = ms
	r.mu.Unlock()
	r.cfg.Transport.SetPeers(ms)
	return nil
}

// applyEntries applies committed entries: the store writes among them in
// one store transaction (one commit, not one per entry), up to each
// membership change, which applies after the entries before it.
func (r *Replica) applyEntries(ents []*pb.Entry) error {
	for len(ents) > 0 {
		n := len(ents)
		for i, e := range ents {
			if e.GetType() != pb.EntryNormal {
				n = i + 1
				break
			}
		}
		if err := r.applyRun(ents[:n]); err != nil {
			return err
		}
		ents = ents[n:]
	}
	return nil
}

// applyRun applies entries of which only the last may change the
// membership, and answers the callers of the writes that are ours. The
// store's own outcome of a write (a conflict, say) is the write's, the
// same on every server; a write the store already has (replayed after a
// restart or a snapshot) is skipped.
func (r *Replica) applyRun(run []*pb.Entry) error {
	batch := make([]store.ApplyEntry, len(run))
	props := make([]*proposal, len(run))
	for i, e := range run {
		batch[i].Index = e.GetIndex()
		if e.GetType() != pb.EntryNormal || len(e.GetData()) == 0 {
			continue
		}
		p := &proposal{}
		if err := json.Unmarshal(e.GetData(), p); err != nil {
			r.cfg.Logf("replica: entry %d: %v", e.GetIndex(), err)
			continue // no write: only its index applies
		}
		batch[i].Cmd, props[i] = &p.Cmd, p
	}
	res, err := r.st.ApplyBatch(batch)
	if err != nil {
		return fmt.Errorf("apply entries %d-%d: %w", batch[0].Index, batch[len(batch)-1].Index, err)
	}
	for i, p := range props {
		if p != nil {
			r.answer(p, result{kv: res[i].KV, err: res[i].Err})
		} else if res[i].Err != nil && !errors.Is(res[i].Err, store.ErrApplied) {
			return fmt.Errorf("apply entry %d: %w", batch[i].Index, res[i].Err)
		}
	}
	if last := run[len(run)-1]; last.GetType() == pb.EntryConfChange {
		cc := &pb.ConfChange{}
		if err := proto.Unmarshal(last.GetData(), cc); err != nil {
			return fmt.Errorf("apply conf change %d: %w", last.GetIndex(), err)
		}
		if err := r.applyConfChange(cc); err != nil {
			return err
		}
	}
	r.setApplied(run[len(run)-1].GetIndex())
	return nil
}

// answer hands a write's outcome to its caller, if it is ours and waits.
func (r *Replica) answer(p *proposal, res result) {
	if p.From != r.cfg.ID {
		return
	}
	r.mu.Lock()
	ch, ok := r.waiting[p.Seq]
	delete(r.waiting, p.Seq)
	r.mu.Unlock()
	if ok {
		ch <- res
	}
}

func (r *Replica) applyConfChange(cc *pb.ConfChange) error {
	cs := r.node.ApplyConfChange(cc)
	r.mu.Lock()
	r.confState = cs
	ms := make(map[uint64]Member, len(r.members)+1)
	for id, m := range r.members {
		ms[id] = m
	}
	r.mu.Unlock()
	id := cc.GetNodeId()
	switch cc.GetType() {
	case pb.ConfChangeAddNode, pb.ConfChangeAddLearnerNode, pb.ConfChangeUpdateNode:
		ms[id] = Member{ID: id, URL: string(cc.GetContext())}
		// a new server catches up from a snapshot, and refuses one
		// whose members leave it out
		r.mu.Lock()
		r.snapNow = true
		r.mu.Unlock()
	case pb.ConfChangeRemoveNode:
		delete(ms, id)
		if id == r.cfg.ID {
			r.mu.Lock()
			r.removed = true
			r.mu.Unlock()
		}
	}
	return r.setMembers(ms)
}

func (r *Replica) setApplied(i uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if i <= r.applied {
		return
	}
	r.applied = i
	close(r.appliedCh)
	r.appliedCh = make(chan struct{})
}

func (r *Replica) readStates(rs []raft.ReadState) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range rs {
		if len(s.RequestCtx) != 8 {
			continue
		}
		seq := binary.BigEndian.Uint64(s.RequestCtx)
		if ch, ok := r.reads[seq]; ok {
			ch <- s.Index
			delete(r.reads, seq)
		}
	}
}

// maybeSnapshot snapshots once SnapshotEvery entries applied since the
// last (or a server was added), keeping SnapshotKeep entries behind it.
func (r *Replica) maybeSnapshot() error {
	r.mu.Lock()
	applied, last, cs, now := r.applied, r.snapIndex, r.confState, r.snapNow
	r.snapNow = false
	r.mu.Unlock()
	if applied <= last || (!now && applied-last < r.cfg.SnapshotEvery) {
		return nil
	}
	snap, err := r.ms.CreateSnapshot(applied, cs, nil)
	if err != nil {
		return fmt.Errorf("snapshot at %d: %w", applied, err)
	}
	compact := uint64(0)
	if applied > r.cfg.SnapshotKeep {
		compact = applied - r.cfg.SnapshotKeep
	}
	if err := r.log.snapshot(snap, compact); err != nil {
		return err
	}
	if compact > 0 {
		if err := r.ms.Compact(compact); err != nil && !errors.Is(err, raft.ErrCompacted) {
			return err
		}
	}
	r.mu.Lock()
	r.snapIndex = applied
	r.mu.Unlock()
	return nil
}

// raftLogger sends Raft's warnings and errors to Logf.
type raftLogger struct{ logf func(string, ...any) }

func (l raftLogger) Debug(...any)                {}
func (l raftLogger) Debugf(string, ...any)       {}
func (l raftLogger) Info(...any)                 {}
func (l raftLogger) Infof(string, ...any)        {}
func (l raftLogger) Warning(v ...any)            { l.logf("raft: %s", fmt.Sprint(v...)) }
func (l raftLogger) Warningf(f string, v ...any) { l.logf("raft: "+f, v...) }
func (l raftLogger) Error(v ...any)              { l.logf("raft: %s", fmt.Sprint(v...)) }
func (l raftLogger) Errorf(f string, v ...any)   { l.logf("raft: "+f, v...) }
func (l raftLogger) Fatal(v ...any)              { panic(fmt.Sprint(v...)) }
func (l raftLogger) Fatalf(f string, v ...any)   { panic(fmt.Sprintf(f, v...)) }
func (l raftLogger) Panic(v ...any)              { panic(fmt.Sprint(v...)) }
func (l raftLogger) Panicf(f string, v ...any)   { panic(fmt.Sprintf(f, v...)) }
