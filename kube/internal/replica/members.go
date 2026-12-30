package replica

import (
	"context"
	"fmt"

	"go.etcd.io/raft/v3"
	pb "go.etcd.io/raft/v3/raftpb"
)

// AddMember adds a server to the cluster and waits until this server has
// applied the change. The new server then starts with no Bootstrap, and
// the leader brings it up to date.
func (r *Replica) AddMember(ctx context.Context, m Member) error {
	if m.ID == 0 || m.URL == "" {
		return fmt.Errorf("add member: an id and a URL are required")
	}
	t := pb.ConfChangeAddNode
	cc := &pb.ConfChange{Type: &t, NodeId: &m.ID, Context: []byte(m.URL)}
	return r.changeMembers(ctx, cc, func(ms map[uint64]Member) bool { return ms[m.ID] == m })
}

// RemoveMember removes a server from the cluster and waits until this
// server has applied the change.
func (r *Replica) RemoveMember(ctx context.Context, id uint64) error {
	t := pb.ConfChangeRemoveNode
	cc := &pb.ConfChange{Type: &t, NodeId: &id}
	return r.changeMembers(ctx, cc, func(ms map[uint64]Member) bool { _, ok := ms[id]; return !ok })
}

func (r *Replica) changeMembers(ctx context.Context, cc *pb.ConfChange, done func(map[uint64]Member) bool) error {
	if err := r.failed(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, r.cfg.Timeout)
	defer cancel()
	if err := r.node.ProposeConfChange(ctx, cc); err != nil {
		return r.unavailable(ctx, err)
	}
	for {
		r.mu.Lock()
		ok, ch, err := done(r.members), r.appliedCh, r.err
		r.mu.Unlock()
		switch {
		case ok:
			return nil
		case err != nil:
			return err
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return r.unavailable(ctx, ctx.Err())
		}
	}
}

// Reachable is the servers the leader has heard from within an election
// timeout, this one included; on a server that does not lead, every
// member (it cannot tell).
func (r *Replica) Reachable() []Member {
	members := r.Members()
	st := r.node.Status()
	if st.RaftState != raft.StateLeader {
		return members
	}
	out := members[:0]
	for _, m := range members {
		if m.ID == r.cfg.ID || st.Progress[m.ID].RecentActive {
			out = append(out, m)
		}
	}
	return out
}
