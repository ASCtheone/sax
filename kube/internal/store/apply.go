package store

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"

	bolt "go.etcd.io/bbolt"
)

// ErrApplied is a replicated write whose log index the store already has.
var ErrApplied = errors.New("log index already applied")

// Op is a write's kind.
type Op string

// The writes a replicated log carries.
const (
	OpCreate  Op = "create"
	OpUpdate  Op = "update"
	OpDelete  Op = "delete"
	OpCompact Op = "compact"
)

// Command is one write, as a replicated log carries it: every replica
// applies the same commands in the same order, so they reach the same
// revisions.
type Command struct {
	Op     Op     `json:"op"`
	Key    string `json:"key,omitempty"`
	Value  []byte `json:"value,omitempty"`
	Expect int64  `json:"expect,omitempty"` // Update and Delete
	Rev    int64  `json:"rev,omitempty"`    // Compact
}

// Apply runs c as the write at log index (> 0). The index is saved with
// it, and one at or before the saved index is skipped with ErrApplied,
// so that replaying the log changes nothing; a write refused (a
// conflict, say) still saves its index: that is its outcome on every
// replica.
func (s *Store) Apply(index uint64, c Command) (KeyValue, error) {
	res, err := s.ApplyBatch([]ApplyEntry{{Index: index, Cmd: &c}})
	if err != nil {
		return KeyValue{}, err
	}
	if res[0].Err != nil && c.Op == OpCompact {
		return KeyValue{}, fmt.Errorf("compact to %d: %w", c.Rev, res[0].Err)
	}
	return res[0].KV, res[0].Err
}

// MarkApplied records log index as applied without a write: a replicated
// log's other entries (membership changes, a new leader's empty entry),
// so that the store's index is the log's. An index already applied is
// ErrApplied.
func (s *Store) MarkApplied(index uint64) error {
	res, err := s.ApplyBatch([]ApplyEntry{{Index: index}})
	if err != nil {
		return err
	}
	return res[0].Err
}

// Applied is the log index of the last replicated write (0 if none).
func (s *Store) Applied() (uint64, error) {
	var n uint64
	err := s.view(func(tx *bolt.Tx) error {
		n = applied(tx)
		return nil
	})
	return n, err
}

func applied(tx *bolt.Tx) uint64 {
	if v := tx.Bucket(metaBucket).Get(appliedKey); len(v) == 8 {
		return binary.BigEndian.Uint64(v)
	}
	return 0
}

// markApplied saves index as applied in tx, or fails with ErrApplied if
// it is not past the saved one. Index 0 is not a replicated write.
func markApplied(tx *bolt.Tx, index uint64) error {
	if index == 0 {
		return nil
	}
	if index <= applied(tx) {
		return ErrApplied
	}
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, index)
	return tx.Bucket(metaBucket).Put(appliedKey, b)
}

// Replace swaps the store's contents for a copy of another store (a
// replicated snapshot, as Backup writes it), while it stays open. Watches
// carry on from the new contents: replicas share one history, so their
// next revisions mean the same; one whose revision the copy compacted
// ends with ErrCompacted.
func (s *Store) Replace(r io.Reader) error {
	tmp := s.path + ".replacing"
	if err := writeFile(tmp, r); err != nil {
		return err
	}
	if _, err := Check(tmp); err != nil {
		os.Remove(tmp)
		return err
	}
	s.pubMu.Lock()
	defer s.pubMu.Unlock()
	s.dbMu.Lock()
	err := s.swap(tmp)
	s.dbMu.Unlock()
	if err != nil {
		return err
	}
	var rev, compact int64
	if err := s.view(func(tx *bolt.Tx) error {
		rev, compact = metaInt(tx, revKey), metaInt(tx, compactKey)
		return nil
	}); err != nil {
		return fmt.Errorf("replace the store: %w", err)
	}
	s.cache.reset(rev, compact)
	s.notify()
	return nil
}

// swap closes the database, moves tmp over it and opens it again. The
// caller holds dbMu.
func (s *Store) swap(tmp string) error {
	if err := s.db.Close(); err != nil {
		return fmt.Errorf("replace the store: %w", err)
	}
	moved := os.Rename(tmp, s.path)
	db, err := bolt.Open(s.path, 0o600, &bolt.Options{Timeout: openTimeout})
	if err != nil {
		return fmt.Errorf("replace the store: reopen: %w", err)
	}
	s.db = db
	if moved != nil {
		os.Remove(tmp)
		return fmt.Errorf("replace the store: %w", moved)
	}
	return nil
}

func writeFile(path string, r io.Reader) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("replace the store: %w", err)
	}
	_, err = io.Copy(f, r)
	if serr := f.Sync(); err == nil {
		err = serr
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(path)
		return fmt.Errorf("replace the store: %w", err)
	}
	return nil
}
