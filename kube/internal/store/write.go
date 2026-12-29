package store

import (
	"fmt"

	bolt "go.etcd.io/bbolt"
)

// Create writes key, which must not exist, and returns it as written.
func (s *Store) Create(key string, value []byte) (KeyValue, error) {
	return s.write(key, func(cur *record, _ int64, next int64) (record, error) {
		if cur != nil {
			return record{}, ErrExists
		}
		return record{key: key, value: value, createRev: next}, nil
	})
}

// Update replaces key's value. With expect > 0 the key must still be at
// that revision (its ModRevision), else ErrConflict.
func (s *Store) Update(key string, value []byte, expect int64) (KeyValue, error) {
	return s.write(key, func(cur *record, curRev, _ int64) (record, error) {
		if cur == nil {
			return record{}, ErrNotFound
		}
		if expect > 0 && curRev != expect {
			return record{}, ErrConflict
		}
		return record{key: key, value: value, createRev: cur.createRev}, nil
	})
}

// Delete deletes key and returns its last value. With expect > 0 the key
// must still be at that revision, else ErrConflict. The returned
// KeyValue's ModRevision is the deletion's revision.
func (s *Store) Delete(key string, expect int64) (KeyValue, error) {
	return s.write(key, func(cur *record, curRev, _ int64) (record, error) {
		if cur == nil {
			return record{}, ErrNotFound
		}
		if expect > 0 && curRev != expect {
			return record{}, ErrConflict
		}
		return record{key: key, value: cur.value, createRev: cur.createRev, deleted: true}, nil
	})
}

// write runs decide on key's live record (nil if absent) and its revision,
// and the next revision, then logs the record decide returns at the next
// revision, in one transaction.
func (s *Store) write(key string, decide func(cur *record, curRev, next int64) (record, error)) (KeyValue, error) {
	if key == "" {
		return KeyValue{}, fmt.Errorf("empty key")
	}
	var written KeyValue
	err := s.db.Update(func(tx *bolt.Tx) error {
		cur, curRev, err := live(tx, key)
		if err != nil {
			return err
		}
		next := metaInt(tx, revKey) + 1
		r, err := decide(cur, curRev, next)
		if err != nil {
			return err
		}
		if err := tx.Bucket(logBucket).Put(revBytes(next), r.encode()); err != nil {
			return err
		}
		idx := tx.Bucket(indexBucket)
		if r.deleted {
			err = idx.Delete([]byte(key))
		} else {
			err = idx.Put([]byte(key), revBytes(next))
		}
		if err != nil {
			return err
		}
		written = r.kv(next)
		return putMetaInt(tx, revKey, next)
	})
	if err != nil {
		return KeyValue{}, fmt.Errorf("%s: %w", key, err)
	}
	s.notify()
	return written, nil
}

// live is key's live record and its revision, or nil.
func live(tx *bolt.Tx, key string) (*record, int64, error) {
	v := tx.Bucket(indexBucket).Get([]byte(key))
	if v == nil {
		return nil, 0, nil
	}
	rev, err := revOf(v)
	if err != nil {
		return nil, 0, err
	}
	r, err := decodeAt(tx.Bucket(logBucket).Get(v), rev)
	if err != nil {
		return nil, 0, err
	}
	return &r, rev, nil
}
