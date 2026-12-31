package store

import (
	"bytes"
	"context"
	"fmt"

	bolt "go.etcd.io/bbolt"
)

// EventType is what happened to a key.
type EventType int

const (
	Added EventType = iota + 1
	Modified
	Deleted
)

func (t EventType) String() string {
	switch t {
	case Added:
		return "ADDED"
	case Modified:
		return "MODIFIED"
	case Deleted:
		return "DELETED"
	}
	return fmt.Sprintf("EventType(%d)", int(t))
}

// Event is a change to a key. A watch that fails (its revision was
// compacted while it lagged, or the store failed) ends with an event that
// has Err set.
type Event struct {
	Type EventType
	// KV is the key as written; for Deleted, its last value, with the
	// deletion's ModRevision.
	KV  KeyValue
	Err error
}

// watchBatch is the most log records a watch reads per transaction.
const watchBatch = 256

// Watch sends the changes to keys starting with prefix after revision
// from (0: from now), in revision order, until ctx ends or the store
// closes; then it closes the channel. Changes after from must not be
// compacted yet.
func (s *Store) Watch(ctx context.Context, prefix string, from int64) (<-chan Event, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, ErrClosed
	}
	s.watches.Add(1)
	s.mu.Unlock()
	var compact int64
	err := s.view(func(tx *bolt.Tx) error {
		compact = metaInt(tx, compactKey)
		if from == 0 {
			from = metaInt(tx, revKey)
		}
		return nil
	})
	if err == nil && from < compact {
		err = fmt.Errorf("%w: %d (compacted to %d)", ErrCompacted, from, compact)
	}
	if err != nil {
		s.watches.Done()
		return nil, fmt.Errorf("watch %s: %w", prefix, err)
	}
	ch := make(chan Event)
	go s.follow(ctx, prefix, from, ch)
	return ch, nil
}

// follow sends the log's matching records after last, then waits for
// writes.
func (s *Store) follow(ctx context.Context, prefix string, last int64, ch chan<- Event) {
	defer s.watches.Done()
	defer close(ch)
	send := func(ev Event) bool {
		select {
		case ch <- ev:
			return true
		case <-ctx.Done():
		case <-s.done:
		}
		return false
	}
	for {
		woke := s.changes() // before reading: a write after the read wakes us
		evs, scanned, err := s.eventsSince(prefix, last)
		if err != nil {
			send(Event{Err: fmt.Errorf("watch %s: %w", prefix, err)})
			return
		}
		for _, ev := range evs {
			if !send(ev) {
				return
			}
		}
		read := scanned > last // more may follow: read again before waiting
		last = scanned
		if read {
			continue
		}
		select {
		case <-woke:
		case <-ctx.Done():
			return
		case <-s.done:
			return
		}
	}
}

// eventsSince returns the matching events after revision last, at most
// watchBatch, and the last revision read: from the watch cache, or from
// the log if the cache no longer holds every revision after last.
func (s *Store) eventsSince(prefix string, last int64) ([]Event, int64, error) {
	c := s.cache.after(prefix, last, watchBatch)
	switch {
	case c.compacted > 0:
		return nil, last, fmt.Errorf("%w: %d (compacted to %d)", ErrCompacted, last, c.compacted)
	case c.hit:
		return c.evs, c.last, nil
	}
	return s.eventsAfter(prefix, last)
}

// eventsAfter reads up to watchBatch log records after last and returns
// the matching ones as events, and the last revision read.
func (s *Store) eventsAfter(prefix string, last int64) ([]Event, int64, error) {
	var evs []Event
	scanned := last
	err := s.view(func(tx *bolt.Tx) error {
		if c := metaInt(tx, compactKey); last < c {
			return fmt.Errorf("%w: %d (compacted to %d)", ErrCompacted, last, c)
		}
		c := tx.Bucket(logBucket).Cursor()
		n := 0
		for k, v := c.Seek(revBytes(last + 1)); k != nil && n < watchBatch; k, v = c.Next() {
			n++
			rev, err := revOf(k)
			if err != nil {
				return err
			}
			scanned = rev
			if key, err := recordKey(v); err != nil {
				return fmt.Errorf("revision %d: %w", rev, err)
			} else if !bytes.HasPrefix(key, []byte(prefix)) {
				continue // before copying the value
			}
			r, err := decodeAt(v, rev)
			if err != nil {
				return err
			}
			evs = append(evs, Event{Type: eventType(r, rev), KV: r.kv(rev)})
		}
		return nil
	})
	return evs, scanned, err
}

func eventType(r record, rev int64) EventType {
	switch {
	case r.deleted:
		return Deleted
	case r.createRev == rev:
		return Added
	}
	return Modified
}
