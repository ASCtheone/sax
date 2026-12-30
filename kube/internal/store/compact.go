package store

import (
	"fmt"

	bolt "go.etcd.io/bbolt"
)

// Compact drops the history up to revision rev: lists at, and watches
// from, an earlier revision then fail with ErrCompacted. Each key's last
// record up to rev stays, unless it is a deletion. Compacting to a
// revision already compacted does nothing.
func (s *Store) Compact(rev int64) error { return s.compact(rev, 0) }

// compact is Compact, with the log index of a replicated write (see write).
func (s *Store) compact(rev int64, index uint64) error {
	err := s.update(func(tx *bolt.Tx) error {
		if err := markApplied(tx, index); err != nil {
			return err
		}
		cur, done := metaInt(tx, revKey), metaInt(tx, compactKey)
		if rev > cur {
			return fmt.Errorf("%w: %d (at %d)", ErrFutureRevision, rev, cur)
		}
		if rev <= done {
			return nil
		}
		drop, err := superseded(tx, rev)
		if err != nil {
			return err
		}
		log := tx.Bucket(logBucket)
		for _, r := range drop {
			if err := log.Delete(revBytes(r)); err != nil {
				return err
			}
		}
		return putMetaInt(tx, compactKey, rev)
	})
	if err != nil {
		return fmt.Errorf("compact to %d: %w", rev, s.skip(index, err))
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
		r, err := decodeAt(v, at)
		if err != nil {
			return nil, err
		}
		if prev, ok := last[r.key]; ok {
			drop = append(drop, prev.rev)
		}
		last[r.key] = latest{rev: at, deleted: r.deleted}
	}
	for _, l := range last {
		if l.deleted {
			drop = append(drop, l.rev)
		}
	}
	return drop, nil
}
