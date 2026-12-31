package store

import (
	"errors"
	"fmt"
	"reflect"
	"testing"

	bolt "go.etcd.io/bbolt"
)

func keys(items []KeyValue) []string {
	out := []string{}
	for _, kv := range items {
		out = append(out, fmt.Sprintf("%s=%s@%d", kv.Key, kv.Value, kv.ModRevision))
	}
	return out
}

// history writes:
//
//	1 create /pods/a=1   2 create /pods/b=1   3 create /svc/a=1
//	4 update /pods/a=2   5 delete /pods/b     6 create /pods/c=1
func history(t *testing.T) *Store {
	s, _ := open(t)
	must(t)(s.Create("/pods/a", []byte("1")))
	must(t)(s.Create("/pods/b", []byte("1")))
	must(t)(s.Create("/svc/a", []byte("1")))
	must(t)(s.Update("/pods/a", []byte("2"), 1))
	must(t)(s.Delete("/pods/b", 0))
	must(t)(s.Create("/pods/c", []byte("1")))
	return s
}

func TestList(t *testing.T) {
	s := history(t)
	cases := []struct {
		prefix string
		o      ListOptions
		want   []string
		more   bool
		rev    int64
	}{
		{"/pods/", ListOptions{}, []string{"/pods/a=2@4", "/pods/c=1@6"}, false, 6},
		{"/", ListOptions{}, []string{"/pods/a=2@4", "/pods/c=1@6", "/svc/a=1@3"}, false, 6},
		{"/pods/", ListOptions{Revision: 6}, []string{"/pods/a=2@4", "/pods/c=1@6"}, false, 6},
		{"/pods/", ListOptions{Revision: 2}, []string{"/pods/a=1@1", "/pods/b=1@2"}, false, 2},
		{"/pods/", ListOptions{Revision: 4}, []string{"/pods/a=2@4", "/pods/b=1@2"}, false, 4},
		{"/pods/", ListOptions{Revision: 5}, []string{"/pods/a=2@4"}, false, 5},
		{"/nodes/", ListOptions{}, []string{}, false, 6},
		{"/nodes/", ListOptions{Revision: 3}, []string{}, false, 3},
		// pages, live and as of a revision
		{"/", ListOptions{Limit: 2}, []string{"/pods/a=2@4", "/pods/c=1@6"}, true, 6},
		{"/", ListOptions{Limit: 2, After: "/pods/c"}, []string{"/svc/a=1@3"}, false, 6},
		{"/", ListOptions{Revision: 4, Limit: 2}, []string{"/pods/a=2@4", "/pods/b=1@2"}, true, 4},
		{"/", ListOptions{Revision: 4, Limit: 2, After: "/pods/b"}, []string{"/svc/a=1@3"}, false, 4},
		{"/pods/", ListOptions{Limit: 2}, []string{"/pods/a=2@4", "/pods/c=1@6"}, false, 6},
		// After before the prefix changes nothing
		{"/pods/", ListOptions{After: "/a"}, []string{"/pods/a=2@4", "/pods/c=1@6"}, false, 6},
	}
	for _, c := range cases {
		res, err := s.List(c.prefix, c.o)
		if err != nil {
			t.Errorf("%s %+v: %v", c.prefix, c.o, err)
			continue
		}
		if got := keys(res.Items); !reflect.DeepEqual(got, c.want) || res.More != c.more || res.Revision != c.rev {
			t.Errorf("%s %+v = %v more=%v rev=%d, want %v more=%v rev=%d", c.prefix, c.o, got, res.More, res.Revision, c.want, c.more, c.rev)
		}
	}
	if _, err := s.List("/", ListOptions{Revision: 7}); !errors.Is(err, ErrFutureRevision) {
		t.Errorf("future: %v", err)
	}
}

func TestCompact(t *testing.T) {
	s := history(t)
	if err := s.Compact(5); err != nil {
		t.Fatal(err)
	}
	if _, err := s.List("/", ListOptions{Revision: 4}); !errors.Is(err, ErrCompacted) {
		t.Errorf("list before compaction: %v", err)
	}
	// at and after the compaction, lists are unchanged
	for rev, want := range map[int64][]string{
		5: {"/pods/a=2@4", "/svc/a=1@3"},
		6: {"/pods/a=2@4", "/pods/c=1@6", "/svc/a=1@3"},
	} {
		res, err := s.List("/", ListOptions{Revision: rev})
		if err != nil || !reflect.DeepEqual(keys(res.Items), want) {
			t.Errorf("list at %d after compaction = %v, %v", rev, keys(res.Items), err)
		}
	}
	// the log kept only what lists need: revisions 3 (/svc/a), 4 (/pods/a), 6
	var kept []int64
	s.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket(logBucket).Cursor()
		for k, _ := c.First(); k != nil; k, _ = c.Next() {
			r, _ := revOf(k)
			kept = append(kept, r)
		}
		return nil
	})
	if !reflect.DeepEqual(kept, []int64{3, 4, 6}) {
		t.Errorf("log after compaction = %v", kept)
	}
	if err := s.Compact(3); err != nil { // already compacted: nothing to do
		t.Errorf("compact back: %v", err)
	}
	if c, _ := s.CompactRevision(); c != 5 {
		t.Errorf("compact revision = %d", c)
	}
	if err := s.Compact(9); !errors.Is(err, ErrFutureRevision) {
		t.Errorf("compact future: %v", err)
	}
}

func TestListRemaining(t *testing.T) {
	s := history(t)
	cases := []struct {
		o    ListOptions
		want int64
	}{
		{ListOptions{Limit: 1}, 2},
		{ListOptions{Limit: 2}, 1},
		{ListOptions{Limit: 3}, 0},
		{ListOptions{Revision: 2, Limit: 1}, 1},
		{ListOptions{Revision: 4, Limit: 1, After: "/pods/a"}, 1},
	}
	for _, c := range cases {
		res, err := s.List("/", c.o)
		if err != nil {
			t.Fatal(err)
		}
		if res.Remaining != c.want {
			t.Errorf("%+v: remaining %d, want %d", c.o, res.Remaining, c.want)
		}
	}
}
