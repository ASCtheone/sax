package store

import (
	"fmt"

	bolt "go.etcd.io/bbolt"
)

// Compact drops the history up to revision rev: lists at, and watches
// from, an earlier revision then fail with ErrCompacted. Each key's last
// record up to rev stays, unless it is a deletion. Compacting to a
// revision already compacted does nothing.
func (s *Store) Compact(rev int64) error {
	if rev <= 0 {
		return nil
	}
	o := &op{compact: rev}
	err := s.submit([]*op{o})
	if err == nil {
		err = o.err
	}
	if err != nil {
		return fmt.Errorf("compact to %d: %w", rev, err)
	}
	return nil
}

// compactTx compacts to rev in tx. The database's errors are errFatal.
func compactTx(tx *bolt.Tx, rev int64) error {
	cur, done := metaInt(tx, revKey), metaInt(tx, compactKey)
	if rev > cur {
		return fmt.Errorf("%w: %d (at %d)", ErrFutureRevision, rev, cur)
	}
	if rev <= done {
		return nil
	}
	drop, err := superseded(tx, rev)
	if err != nil {
		return errFatal{err}
	}
	log := tx.Bucket(logBucket)
	for _, r := range drop {
		if err := log.Delete(revBytes(r)); err != nil {
			return errFatal{err}
		}
	}
	if err := putMetaInt(tx, compactKey, rev); err != nil {
		return errFatal{err}
	}
	return nil
}

// superseded is the revisions, up to rev, of the records no list at rev
// or later needs: those a later record (up to rev) replaces, and
// deletions.
func superseded(tx *bolt.Tx, rev int64) ([]int64, error) {
	type latest struct {
		rev     int64
		deleted bool
	}
	last := map[string]latest{}
	var drop []int64
	c := tx.Bucket(logBucket).Cursor()
	for k, v := c.First(); k != nil; k, v = c.Next() {
		at, err := revOf(k)
		if err != nil {
			return nil, err
		}
		if at > rev {
			break
		}
		flags, _, key, _, err := header(v) // the key only: values stay put
		if err != nil {
			return nil, fmt.Errorf("revision %d: %w", at, err)
		}
		if prev, ok := last[string(key)]; ok {
			drop = append(drop, prev.rev)
		}
		last[string(key)] = latest{rev: at, deleted: flags == recordDeleted}
	}
	for _, l := range last {
		if l.deleted {
			drop = append(drop, l.rev)
		}
	}
	return drop, nil
}
