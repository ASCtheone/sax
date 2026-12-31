package store

import (
	"bytes"
	"fmt"
	"sort"

	bolt "go.etcd.io/bbolt"
)

// Get is key's current value.
func (s *Store) Get(key string) (KeyValue, error) {
	var kv KeyValue
	err := s.view(func(tx *bolt.Tx) error {
		r, rev, err := live(tx, key)
		if err != nil {
			return err
		}
		if r == nil {
			return ErrNotFound
		}
		kv = r.kv(rev)
		return nil
	})
	if err != nil {
		return KeyValue{}, fmt.Errorf("%s: %w", key, err)
	}
	return kv, nil
}

// ListOptions narrow a List.
type ListOptions struct {
	// Revision lists the keys as they were then; 0 is the current revision.
	Revision int64
	// Limit is the most keys returned (0: all); More then says whether
	// there are more.
	Limit int
	// After continues a list: only keys after it. Pass the same Revision
	// as the first page's, for a consistent list.
	After string
}

// ListResult is a List's page.
type ListResult struct {
	Items []KeyValue
	// Revision is the revision listed at.
	Revision int64
	More     bool
	// Remaining is how many keys follow the page, when More.
	Remaining int64
}

// List lists the keys starting with prefix, in key order.
func (s *Store) List(prefix string, o ListOptions) (ListResult, error) {
	var res ListResult
	err := s.view(func(tx *bolt.Tx) error {
		cur, compact := metaInt(tx, revKey), metaInt(tx, compactKey)
		rev := o.Revision
		switch {
		case rev == 0:
			rev = cur
		case rev > cur:
			return fmt.Errorf("%w: %d (at %d)", ErrFutureRevision, rev, cur)
		case rev < compact:
			return fmt.Errorf("%w: %d (compacted to %d)", ErrCompacted, rev, compact)
		}
		var err error
		if rev == cur {
			res, err = listLive(tx, prefix, o)
		} else {
			res, err = listAt(tx, prefix, rev, o)
		}
		res.Revision = rev
		return err
	})
	if err != nil {
		return ListResult{}, fmt.Errorf("list %s: %w", prefix, err)
	}
	return res, nil
}

// listLive lists from the index.
func listLive(tx *bolt.Tx, prefix string, o ListOptions) (ListResult, error) {
	var res ListResult
	log := tx.Bucket(logBucket)
	c := tx.Bucket(indexBucket).Cursor()
	k, v := c.Seek([]byte(start(prefix, o.After)))
	for ; k != nil && bytes.HasPrefix(k, []byte(prefix)); k, v = c.Next() {
		if o.Limit > 0 && len(res.Items) == o.Limit {
			res.More = true
			for ; k != nil && bytes.HasPrefix(k, []byte(prefix)); k, _ = c.Next() {
				res.Remaining++
			}
			break
		}
		rev, err := revOf(v)
		if err != nil {
			return ListResult{}, err
		}
		r, err := decodeAt(log.Get(v), rev)
		if err != nil {
			return ListResult{}, err
		}
		res.Items = append(res.Items, r.kv(rev))
	}
	return res, nil
}

// listAt lists as of an earlier revision, from the log: each key's last
// record up to rev. (The log since the last compaction is scanned: fine
// for small clusters; an index by key can replace it.)
//
// Only the records' keys are read in the scan; the values listed are
// decoded at the end.
func listAt(tx *bolt.Tx, prefix string, rev int64, o ListOptions) (ListResult, error) {
	last := map[string]int64{} // key -> its last record's revision; < 0: a deletion
	from := []byte(start(prefix, o.After))
	log := tx.Bucket(logBucket)
	c := log.Cursor()
	for k, v := c.First(); k != nil; k, v = c.Next() {
		at, err := revOf(k)
		if err != nil {
			return ListResult{}, err
		}
		if at > rev {
			break
		}
		flags, _, key, _, err := header(v)
		if err != nil {
			return ListResult{}, fmt.Errorf("revision %d: %w", at, err)
		}
		if !bytes.HasPrefix(key, []byte(prefix)) || bytes.Compare(key, from) < 0 {
			continue
		}
		if flags == recordDeleted {
			at = -at
		}
		last[string(key)] = at
	}
	keys := make([]string, 0, len(last))
	for k, at := range last {
		if at > 0 {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var res ListResult
	if o.Limit > 0 && len(keys) > o.Limit {
		res.Remaining = int64(len(keys) - o.Limit)
		keys, res.More = keys[:o.Limit], true
	}
	for _, k := range keys {
		r, err := decodeAt(log.Get(revBytes(last[k])), last[k])
		if err != nil {
			return ListResult{}, err
		}
		res.Items = append(res.Items, r.kv(last[k]))
	}
	return res, nil
}

// start is the first key a list may return.
func start(prefix, after string) string {
	if after != "" && after+"\x00" > prefix {
		return after + "\x00"
	}
	return prefix
}
