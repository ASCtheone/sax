package store

import (
	"errors"
	"fmt"

	bolt "go.etcd.io/bbolt"
)

// Writes commit in groups: one goroutine takes every write waiting and
// commits them in one bbolt transaction, so one fsync covers them all.
// Under load a write waits for one commit at most, not for every write
// queued before it; each still gets the next revision, in the order the
// group holds them, and fails or succeeds on its own.

// maxGroup is the most operations one transaction commits.
const maxGroup = 1024

// op is one operation of a group: a write (decide set), a compaction
// (compact set), or neither: a replicated log index marked applied.
type op struct {
	key     string
	index   uint64 // a replicated write's log index, else 0
	decide  decision
	compact int64
	fail    error // the outcome, decided before the transaction (an unknown op)

	kv  KeyValue
	err error
}

// ApplyEntry is one replicated log entry for ApplyBatch: a command, or
// (Cmd nil) an entry that only marks its index applied.
type ApplyEntry struct {
	Index uint64
	Cmd   *Command
}

// ApplyResult is an entry's outcome; see Apply and MarkApplied.
type ApplyResult struct {
	KV  KeyValue
	Err error
}

// ApplyBatch applies entries, in order, in one transaction: as Apply or
// MarkApplied would one by one, at the cost of one commit. Each entry
// has its own result; an error here (or in every result) is the store's
// failure.
func (s *Store) ApplyBatch(entries []ApplyEntry) ([]ApplyResult, error) {
	ops := make([]*op, len(entries))
	for i, e := range entries {
		if e.Index == 0 {
			return nil, fmt.Errorf("apply: log index 0")
		}
		if e.Cmd == nil {
			ops[i] = &op{index: e.Index}
		} else {
			ops[i] = commandOp(e.Index, *e.Cmd)
		}
	}
	if err := s.submit(ops); err != nil {
		return nil, err
	}
	out := make([]ApplyResult, len(ops))
	for i, o := range ops {
		out[i] = ApplyResult{KV: o.kv, Err: o.err}
	}
	return out, nil
}

func commandOp(index uint64, c Command) *op {
	switch c.Op {
	case OpCreate:
		return &op{key: c.Key, index: index, decide: createDecision(c.Key, c.Value)}
	case OpUpdate:
		return &op{key: c.Key, index: index, decide: updateDecision(c.Key, c.Value, c.Expect)}
	case OpDelete:
		return &op{key: c.Key, index: index, decide: deleteDecision(c.Key, c.Expect)}
	case OpCompact:
		return &op{index: index, compact: c.Rev}
	}
	return &op{index: index, fail: fmt.Errorf("apply: unknown op %q", c.Op)}
}

// group is operations a caller submits together, and where it waits.
type group struct {
	ops  []*op
	err  error // the transaction's failure, for every op
	done chan struct{}
}

// submit commits ops (in a group with others') and fills in their
// outcomes. Its error is the store's: closed, or the transaction failed.
func (s *Store) submit(ops []*op) error {
	g := &group{ops: ops, done: make(chan struct{})}
	select {
	case s.groups <- g:
	case <-s.done:
		return ErrClosed
	}
	<-g.done
	return g.err
}

// commitLoop commits the groups submitted, until the store closes.
func (s *Store) commitLoop() {
	defer close(s.committed)
	for {
		var gs []*group
		select {
		case g := <-s.groups:
			gs = append(gs, g)
		case <-s.done:
			return
		}
		n := len(gs[0].ops)
	more:
		for n < maxGroup {
			select {
			case g := <-s.groups:
				gs, n = append(gs, g), n+len(g.ops)
			default:
				break more
			}
		}
		s.commit(gs)
	}
}

// commit runs the groups' operations in one transaction, publishes their
// events to the watches, then answers the callers.
func (s *Store) commit(gs []*group) {
	var evs []Event
	compacted := int64(0)
	s.pubMu.Lock()
	defer s.pubMu.Unlock()
	err := s.update(func(tx *bolt.Tx) error {
		evs, compacted = evs[:0], 0
		for _, g := range gs {
			for _, o := range g.ops {
				ev, c, err := s.run(tx, o)
				if err != nil {
					return err
				}
				if ev != nil {
					evs = append(evs, *ev)
				}
				compacted = max(compacted, c)
			}
		}
		return nil
	})
	if err == nil {
		s.publish(evs, compacted)
	}
	for _, g := range gs {
		g.err = err
		close(g.done)
	}
}

// errFatal marks an operation's error that must fail the transaction: the
// database's, not the operation's outcome.
type errFatal struct{ err error }

func (e errFatal) Error() string { return e.err.Error() }
func (e errFatal) Unwrap() error { return e.err }

// run runs o in tx and sets its outcome. Its event is a write's; c is the
// revision a compaction reached. An error is the transaction's failure.
// A replicated operation saves its index first, so one refused still
// counts as applied (the same outcome on every replica); one whose index
// is applied already is skipped with ErrApplied.
func (s *Store) run(tx *bolt.Tx, o *op) (ev *Event, c int64, err error) {
	o.kv, o.err = KeyValue{}, nil
	if err := markApplied(tx, o.index); err != nil {
		if errors.Is(err, ErrApplied) {
			o.err = err
			return nil, 0, nil
		}
		return nil, 0, err
	}
	switch {
	case o.fail != nil:
		o.err = o.fail
	case o.decide != nil:
		var r record
		var rev int64
		r, rev, o.err = writeTx(tx, o.key, o.decide)
		if o.err == nil {
			o.kv = r.kv(rev)
			kv := o.kv
			kv.Value = append([]byte(nil), kv.Value...) // the watches' own copy
			ev = &Event{Type: eventType(r, rev), KV: kv}
		}
	case o.compact > 0:
		o.err = compactTx(tx, o.compact)
		if o.err == nil {
			c = o.compact
		}
	}
	var fatal errFatal
	if errors.As(o.err, &fatal) {
		return nil, 0, fatal.err
	}
	return ev, c, nil
}
