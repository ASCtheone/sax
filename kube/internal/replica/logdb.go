package replica

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"time"

	bolt "go.etcd.io/bbolt"
	"go.etcd.io/raft/v3"
	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"
)

// logDB keeps a replica's Raft state on disk, in a bbolt file beside the
// store's:
//
//	entries  index -> entry: the log since the last snapshot
//	state    "hard" -> hard state; "snap" -> the last snapshot's metadata
//	members  id -> member: the cluster's servers
//
// A snapshot's data is not kept here: it is the store itself.
type logDB struct {
	db *bolt.DB
}

var (
	entriesBucket = []byte("entries")
	stateBucket   = []byte("state")
	membersBucket = []byte("members")
	hardKey       = []byte("hard")
	snapKey       = []byte("snap")
)

// Member is a server in the cluster: its Raft id and where its peers
// reach it.
type Member struct {
	ID  uint64 `json:"id"`
	URL string `json:"url"`
}

func openLog(path string) (*logDB, error) {
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: 2 * time.Second})
	if err != nil {
		return nil, fmt.Errorf("open raft log %s: %w", path, err)
	}
	err = db.Update(func(tx *bolt.Tx) error {
		for _, b := range [][]byte{entriesBucket, stateBucket, membersBucket} {
			if _, err := tx.CreateBucketIfNotExists(b); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("open raft log %s: %w", path, err)
	}
	return &logDB{db: db}, nil
}

func (l *logDB) close() error { return l.db.Close() }

func indexKey(i uint64) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, i)
	return b
}

// load fills ms with the saved state and says whether there was any:
// none means a replica that never ran.
func (l *logDB) load(ms *raft.MemoryStorage) (bool, error) {
	found := false
	err := l.db.View(func(tx *bolt.Tx) error {
		st := tx.Bucket(stateBucket)
		if v := st.Get(snapKey); v != nil {
			snap := &pb.Snapshot{}
			if err := proto.Unmarshal(v, snap); err != nil {
				return fmt.Errorf("snapshot: %w", err)
			}
			if err := ms.ApplySnapshot(snap); err != nil {
				return err
			}
			found = true
		}
		if v := st.Get(hardKey); v != nil {
			hs := &pb.HardState{}
			if err := proto.Unmarshal(v, hs); err != nil {
				return fmt.Errorf("hard state: %w", err)
			}
			if err := ms.SetHardState(hs); err != nil {
				return err
			}
			found = true
		}
		var ents []*pb.Entry
		err := tx.Bucket(entriesBucket).ForEach(func(_, v []byte) error {
			e := &pb.Entry{}
			if err := proto.Unmarshal(v, e); err != nil {
				return fmt.Errorf("entry: %w", err)
			}
			ents = append(ents, e)
			return nil
		})
		if err != nil {
			return err
		}
		found = found || len(ents) > 0
		return ms.Append(ents)
	})
	if err != nil {
		return false, fmt.Errorf("load raft log: %w", err)
	}
	return found, nil
}

// save writes a Ready's snapshot, entries and hard state in one
// transaction. New entries replace any saved from their first index on:
// a new leader may have overwritten an uncommitted suffix.
func (l *logDB) save(snap *pb.Snapshot, hs *pb.HardState, ents []*pb.Entry) error {
	err := l.db.Update(func(tx *bolt.Tx) error {
		if !raft.IsEmptySnap(snap) {
			if err := putSnap(tx, snap); err != nil {
				return err
			}
		}
		if len(ents) > 0 {
			if err := truncateFrom(tx, ents[0].GetIndex()); err != nil {
				return err
			}
		}
		b := tx.Bucket(entriesBucket)
		for _, e := range ents {
			v, err := proto.Marshal(e)
			if err != nil {
				return err
			}
			if err := b.Put(indexKey(e.GetIndex()), v); err != nil {
				return err
			}
		}
		if raft.IsEmptyHardState(hs) {
			return nil
		}
		v, err := proto.Marshal(hs)
		if err != nil {
			return err
		}
		return tx.Bucket(stateBucket).Put(hardKey, v)
	})
	if err != nil {
		return fmt.Errorf("save raft log: %w", err)
	}
	return nil
}

// putSnap saves a snapshot's metadata and drops the entries it covers.
func putSnap(tx *bolt.Tx, snap *pb.Snapshot) error {
	meta := &pb.Snapshot{Metadata: snap.GetMetadata()}
	v, err := proto.Marshal(meta)
	if err != nil {
		return err
	}
	if err := tx.Bucket(stateBucket).Put(snapKey, v); err != nil {
		return err
	}
	return dropThrough(tx, snap.GetMetadata().GetIndex())
}

// snapshot saves a snapshot taken locally, then drops the entries
// through compact (at or before the snapshot's index).
func (l *logDB) snapshot(snap *pb.Snapshot, compact uint64) error {
	err := l.db.Update(func(tx *bolt.Tx) error {
		meta := &pb.Snapshot{Metadata: snap.GetMetadata()}
		v, err := proto.Marshal(meta)
		if err != nil {
			return err
		}
		if err := tx.Bucket(stateBucket).Put(snapKey, v); err != nil {
			return err
		}
		return dropThrough(tx, compact)
	})
	if err != nil {
		return fmt.Errorf("save raft snapshot: %w", err)
	}
	return nil
}

func dropThrough(tx *bolt.Tx, index uint64) error {
	c := tx.Bucket(entriesBucket).Cursor()
	for k, _ := c.First(); k != nil && binary.BigEndian.Uint64(k) <= index; k, _ = c.First() {
		if err := c.Delete(); err != nil {
			return err
		}
	}
	return nil
}

func truncateFrom(tx *bolt.Tx, index uint64) error {
	c := tx.Bucket(entriesBucket).Cursor()
	for k, _ := c.Seek(indexKey(index)); k != nil; k, _ = c.Seek(indexKey(index)) {
		if err := c.Delete(); err != nil {
			return err
		}
	}
	return nil
}

// members are the saved servers, by id.
func (l *logDB) members() (map[uint64]Member, error) {
	ms := map[uint64]Member{}
	err := l.db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(membersBucket).ForEach(func(_, v []byte) error {
			var m Member
			if err := json.Unmarshal(v, &m); err != nil {
				return err
			}
			ms[m.ID] = m
			return nil
		})
	})
	if err != nil {
		return nil, fmt.Errorf("load members: %w", err)
	}
	return ms, nil
}

// setMembers replaces the saved servers.
func (l *logDB) setMembers(ms map[uint64]Member) error {
	err := l.db.Update(func(tx *bolt.Tx) error {
		if err := tx.DeleteBucket(membersBucket); err != nil {
			return err
		}
		b, err := tx.CreateBucket(membersBucket)
		if err != nil {
			return err
		}
		for id, m := range ms {
			v, err := json.Marshal(m)
			if err != nil {
				return err
			}
			if err := b.Put(indexKey(id), v); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("save members: %w", err)
	}
	return nil
}
