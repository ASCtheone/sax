package store

import (
	"fmt"

	bolt "go.etcd.io/bbolt"
)

// Create writes key, which must not exist, and returns it as written.
func (s *Store) Create(key string, value []byte) (KeyValue, error) {
	return s.write(key, createDecision(key, value))
}

// Update replaces key's value. With expect > 0 the key must still be at
// that revision (its ModRevision), else ErrConflict.
func (s *Store) Update(key string, value []byte, expect int64) (KeyValue, error) {
	return s.write(key, updateDecision(key, value, expect))
}

// Delete deletes key and returns its last value. With expect > 0 the key
// must still be at that revision, else ErrConflict. The returned
// KeyValue's ModRevision is the deletion's revision.
func (s *Store) Delete(key string, expect int64) (KeyValue, error) {
	return s.write(key, deleteDecision(key, expect))
}

type decision func(cur *record, curRev, next int64) (record, error)

func createDecision(key string, value []byte) decision {
	return func(cur *record, _ int64, next int64) (record, error) {
		if cur != nil {
			return record{}, ErrExists
		}
		return record{key: key, value: value, createRev: next}, nil
	}
}

func updateDecision(key string, value []byte, expect int64) decision {
	return func(cur *record, curRev, _ int64) (record, error) {
		if cur == nil {
			return record{}, ErrNotFound
		}
		if expect > 0 && curRev != expect {
			return record{}, ErrConflict
		}
		return record{key: key, value: value, createRev: cur.createRev}, nil
	}
}

func deleteDecision(key string, expect int64) decision {
	return func(cur *record, curRev, _ int64) (record, error) {
		if cur == nil {
			return record{}, ErrNotFound
		}
		if expect > 0 && curRev != expect {
			return record{}, ErrConflict
		}
		return record{key: key, value: cur.value, createRev: cur.createRev, deleted: true}, nil
	}
}

// write commits a write of key (see writeTx) in the next group, and
// returns it as written.
func (s *Store) write(key string, decide decision) (KeyValue, error) {
	o := &op{key: key, decide: decide}
	if err := s.submit([]*op{o}); err != nil {
		return KeyValue{}, fmt.Errorf("%s: %w", key, err)
	}
	return o.kv, o.err
}

// writeTx runs decide on key's live record (nil if absent) and its
// revision, and the next revision, then logs the record decide returns at
// the next revision, in tx. A refused write changes nothing; the
// database's errors are errFatal.
func writeTx(tx *bolt.Tx, key string, decide decision) (record, int64, error) {
	if key == "" {
		return record{}, 0, fmt.Errorf("empty key")
	}
	cur, curRev, err := live(tx, key)
	if err != nil {
		return record{}, 0, fmt.Errorf("%s: %w", key, errFatal{err})
	}
	next := metaInt(tx, revKey) + 1
	r, err := decide(cur, curRev, next)
	if err != nil {
		return record{}, 0, fmt.Errorf("%s: %w", key, err)
	}
	if err := tx.Bucket(logBucket).Put(revBytes(next), r.encode()); err != nil {
		return record{}, 0, errFatal{err}
	}
	idx := tx.Bucket(indexBucket)
	if r.deleted {
		err = idx.Delete([]byte(key))
	} else {
		err = idx.Put([]byte(key), revBytes(next))
	}
	if err == nil {
		err = putMetaInt(tx, revKey, next)
	}
	if err != nil {
		return record{}, 0, errFatal{err}
	}
	return r, next, nil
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
