// Package store is sax k's storage: a revisioned key-value store with the
// part of etcd's behaviour the API server needs. Every write gets the next
// revision; reads can list as of an earlier revision; watches replay every
// change after a revision, then follow new ones; compaction drops history
// up to a revision; writes can require a key's current revision. A Raft
// store can replace it later behind the same methods.
//
// On disk (bbolt) the store keeps three buckets:
//
//	log    revision -> record: every write since the last compaction
//	index  key -> revision of its live record (deleted keys are absent)
//	meta   the current and the compacted revisions
//
// Writes commit in groups (commit.go), one fsync for every write waiting,
// and watches read the latest events from memory (cache.go), not the log.
package store

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	bolt "go.etcd.io/bbolt"
)

// Errors, for errors.Is.
var (
	ErrNotFound       = errors.New("key not found")
	ErrExists         = errors.New("key already exists")
	ErrConflict       = errors.New("revision conflict: the key changed")
	ErrCompacted      = errors.New("revision compacted")
	ErrFutureRevision = errors.New("revision not reached yet")
	ErrClosed         = errors.New("store closed")
)

// KeyValue is a key's value at a revision.
type KeyValue struct {
	Key   string
	Value []byte
	// CreateRevision is when the key was created; ModRevision is when it
	// was last written (for a deletion event: when it was deleted).
	CreateRevision, ModRevision int64
}

var (
	logBucket   = []byte("log")
	indexBucket = []byte("index")
	metaBucket  = []byte("meta")
	revKey      = []byte("rev")
	appliedKey  = []byte("applied")
	compactKey  = []byte("compact")
)

// openTimeout bounds waiting for another process's lock on the file.
const openTimeout = 2 * time.Second

// Store is a store open on one file. Its methods are safe for concurrent
// use.
type Store struct {
	path string

	dbMu sync.RWMutex // held for reading by every transaction; Replace swaps db
	db   *bolt.DB

	mu      sync.Mutex
	changed chan struct{} // closed, and replaced, on each write
	done    chan struct{} // closed by Close
	closed  bool
	watches sync.WaitGroup

	groups    chan *group   // writes waiting for commitLoop
	committed chan struct{} // closed when commitLoop ends
	// pubMu orders a commit and its events' publication against Replace
	pubMu sync.Mutex
	cache *watchCache
}

// Open opens the store in file path, creating it if needed.
func Open(path string) (*Store, error) {
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: openTimeout})
	if err != nil {
		return nil, fmt.Errorf("open store %s: %w", path, err)
	}
	var rev, compact int64
	err = db.Update(func(tx *bolt.Tx) error {
		for _, b := range [][]byte{logBucket, indexBucket, metaBucket} {
			if _, err := tx.CreateBucketIfNotExists(b); err != nil {
				return err
			}
		}
		rev, compact = metaInt(tx, revKey), metaInt(tx, compactKey)
		return nil
	})
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("open store %s: %w", path, err)
	}
	s := &Store{path: path, db: db, changed: make(chan struct{}), done: make(chan struct{}),
		groups: make(chan *group), committed: make(chan struct{}),
		cache: newWatchCache(rev, compact, cacheEvents, cacheBytes)}
	go s.commitLoop()
	return s, nil
}

// Close ends the watches and the writes, and closes the file.
func (s *Store) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	close(s.done)
	s.mu.Unlock()
	s.watches.Wait()
	<-s.committed
	s.dbMu.Lock()
	defer s.dbMu.Unlock()
	return s.db.Close()
}

// Revision is the store's current revision (0 before the first write).
func (s *Store) Revision() (int64, error) {
	var rev int64
	err := s.view(func(tx *bolt.Tx) error {
		rev = metaInt(tx, revKey)
		return nil
	})
	return rev, err
}

// CompactRevision is the revision of the last compaction (0 if none).
func (s *Store) CompactRevision() (int64, error) {
	var rev int64
	err := s.view(func(tx *bolt.Tx) error {
		rev = metaInt(tx, compactKey)
		return nil
	})
	return rev, err
}

// view and update run fn in a read or a write transaction.
func (s *Store) view(fn func(*bolt.Tx) error) error {
	s.dbMu.RLock()
	defer s.dbMu.RUnlock()
	return s.db.View(fn)
}

func (s *Store) update(fn func(*bolt.Tx) error) error {
	s.dbMu.RLock()
	defer s.dbMu.RUnlock()
	return s.db.Update(fn)
}

// publish hands a commit's events to the watches.
func (s *Store) publish(evs []Event, compacted int64) {
	s.cache.add(evs, compacted)
	s.notify()
}

// notify wakes the watches after a write.
func (s *Store) notify() {
	s.mu.Lock()
	close(s.changed)
	s.changed = make(chan struct{})
	s.mu.Unlock()
}

// changes is closed at the next write.
func (s *Store) changes() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changed
}

func metaInt(tx *bolt.Tx, k []byte) int64 {
	if v := tx.Bucket(metaBucket).Get(k); len(v) == 8 {
		return int64(binary.BigEndian.Uint64(v))
	}
	return 0
}

func putMetaInt(tx *bolt.Tx, k []byte, n int64) error {
	return tx.Bucket(metaBucket).Put(k, revBytes(n))
}

// revBytes is a revision as a log key: big-endian, so keys sort by revision.
func revBytes(rev int64) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, uint64(rev))
	return b
}

func revOf(b []byte) (int64, error) {
	if len(b) != 8 {
		return 0, fmt.Errorf("corrupt revision %x", b)
	}
	return int64(binary.BigEndian.Uint64(b)), nil
}

// KV is what the API server needs of a store: this one, or a replicated
// one.
type KV interface {
	Get(key string) (KeyValue, error)
	List(prefix string, o ListOptions) (ListResult, error)
	Create(key string, value []byte) (KeyValue, error)
	Update(key string, value []byte, expect int64) (KeyValue, error)
	Delete(key string, expect int64) (KeyValue, error)
	Watch(ctx context.Context, prefix string, from int64) (<-chan Event, error)
	Compact(rev int64) error
	Revision() (int64, error)
	CompactRevision() (int64, error)
	Backup(w io.Writer) (int64, error)
	Close() error
}

var _ KV = (*Store)(nil)
