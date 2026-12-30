package replica

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/asc/sax/kube/internal/store"
)

// The replica is a store.KV: writes go through Raft, reads wait for this
// server to catch up with the leader, watches and backups are local.
var _ store.KV = (*Replica)(nil)

// Create, Update, Delete and Compact are the store's, replicated.
func (r *Replica) Create(key string, value []byte) (store.KeyValue, error) {
	return r.propose(store.Command{Op: store.OpCreate, Key: key, Value: value})
}

func (r *Replica) Update(key string, value []byte, expect int64) (store.KeyValue, error) {
	return r.propose(store.Command{Op: store.OpUpdate, Key: key, Value: value, Expect: expect})
}

func (r *Replica) Delete(key string, expect int64) (store.KeyValue, error) {
	return r.propose(store.Command{Op: store.OpDelete, Key: key, Expect: expect})
}

func (r *Replica) Compact(rev int64) error {
	_, err := r.propose(store.Command{Op: store.OpCompact, Rev: rev})
	return err
}

// Get and List read this server's store once it has applied everything
// the leader had committed when asked; a List at a past revision needs no
// wait.
func (r *Replica) Get(key string) (store.KeyValue, error) {
	if err := r.linearize(); err != nil {
		return store.KeyValue{}, fmt.Errorf("%s: %w", key, err)
	}
	return r.st.Get(key)
}

func (r *Replica) List(prefix string, o store.ListOptions) (store.ListResult, error) {
	if o.Revision == 0 {
		if err := r.linearize(); err != nil {
			return store.ListResult{}, fmt.Errorf("list %s: %w", prefix, err)
		}
	}
	return r.st.List(prefix, o)
}

// Watch, Revision, CompactRevision and Backup are this server's store's.
func (r *Replica) Watch(ctx context.Context, prefix string, from int64) (<-chan store.Event, error) {
	return r.st.Watch(ctx, prefix, from)
}

func (r *Replica) Revision() (int64, error)          { return r.st.Revision() }
func (r *Replica) CompactRevision() (int64, error)   { return r.st.CompactRevision() }
func (r *Replica) Backup(w io.Writer) (int64, error) { return r.st.Backup(w) }

// Close stops the replica, then closes the store.
func (r *Replica) Close() error {
	r.Stop()
	return r.st.Close()
}

// propose puts a write in the Raft log and waits for it to apply here.
func (r *Replica) propose(c store.Command) (store.KeyValue, error) {
	if err := r.failed(); err != nil {
		return store.KeyValue{}, err
	}
	seq := r.next()
	data, err := json.Marshal(proposal{From: r.cfg.ID, Seq: seq, Cmd: c})
	if err != nil {
		return store.KeyValue{}, err
	}
	ch := make(chan result, 1)
	r.mu.Lock()
	r.waiting[seq] = ch
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.waiting, seq)
		r.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), r.cfg.Timeout)
	defer cancel()
	if err := r.waitLeader(ctx); err != nil {
		return store.KeyValue{}, err
	}
	if err := r.node.Propose(ctx, data); err != nil {
		return store.KeyValue{}, r.unavailable(ctx, err)
	}
	select {
	case res := <-ch:
		return res.kv, res.err
	case <-ctx.Done():
		return store.KeyValue{}, r.unavailable(ctx, ctx.Err())
	}
}

// linearize waits until this server has applied what the leader had
// committed when it was called.
func (r *Replica) linearize() error {
	ctx, cancel := context.WithTimeout(context.Background(), r.cfg.Timeout)
	defer cancel()
	return r.linearizeCtx(ctx)
}

// Ready is whether this server can serve a linearizable read within
// timeout: it is in touch with a quorum and caught up.
func (r *Replica) Ready(timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return r.linearizeCtx(ctx)
}

func (r *Replica) linearizeCtx(ctx context.Context) error {
	if err := r.failed(); err != nil {
		return err
	}
	seq := r.next()
	ch := make(chan uint64, 1)
	r.mu.Lock()
	r.reads[seq] = ch
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.reads, seq)
		r.mu.Unlock()
	}()
	rctx := make([]byte, 8)
	binary.BigEndian.PutUint64(rctx, seq)
	if err := r.waitLeader(ctx); err != nil {
		return err
	}
	if err := r.node.ReadIndex(ctx, rctx); err != nil {
		return r.unavailable(ctx, err)
	}
	var index uint64
	select {
	case index = <-ch:
	case <-ctx.Done():
		return r.unavailable(ctx, ctx.Err())
	case <-r.done:
		return r.failed()
	}
	return r.waitApplied(ctx, index)
}

// waitLeader waits until a leader is known: Raft drops what is proposed
// or read without one.
func (r *Replica) waitLeader(ctx context.Context) error {
	for {
		r.mu.Lock()
		lead, ch, err := r.lead, r.leadCh, r.err
		r.mu.Unlock()
		switch {
		case err != nil:
			return err
		case lead != 0:
			return nil
		}
		select {
		case <-ch:
		case <-r.done:
			return r.failed()
		case <-ctx.Done():
			return r.unavailable(ctx, ctx.Err())
		}
	}
}

func (r *Replica) waitApplied(ctx context.Context, index uint64) error {
	for {
		r.mu.Lock()
		applied, ch, err := r.applied, r.appliedCh, r.err
		r.mu.Unlock()
		if err != nil {
			return err
		}
		if applied >= index {
			return nil
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return r.unavailable(ctx, ctx.Err())
		}
	}
}

// unavailable is the error for a call the cluster did not answer.
func (r *Replica) unavailable(ctx context.Context, err error) error {
	if ferr := r.failed(); ferr != nil {
		return ferr
	}
	if ctx.Err() != nil {
		return ErrUnavailable
	}
	return fmt.Errorf("%w: %v", ErrUnavailable, err)
}
