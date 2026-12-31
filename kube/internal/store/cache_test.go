package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
)

func cacheEvent(rev int64, key string, size int) Event {
	return Event{Type: Modified, KV: KeyValue{Key: key, Value: make([]byte, size), ModRevision: rev}}
}

func revs(evs []Event) []int64 {
	out := make([]int64, len(evs))
	for i, ev := range evs {
		out[i] = ev.KV.ModRevision
	}
	return out
}

func TestWatchCache(t *testing.T) {
	c := newWatchCache(10, 0, 4, 1<<20)
	if r := c.after("/", 10, 100); !r.hit || len(r.evs) != 0 || r.last != 10 {
		t.Fatalf("empty cache = %+v", r)
	}
	if r := c.after("/", 9, 100); r.hit {
		t.Fatalf("a revision before the cache: %+v", r)
	}
	for rev := int64(11); rev <= 16; rev++ {
		c.add([]Event{cacheEvent(rev, fmt.Sprintf("/%c/x", 'a'+rev%2), 1)}, 0)
	}
	// 4 kept: 13..16
	if r := c.after("/", 11, 100); r.hit {
		t.Fatalf("evicted revisions served: %+v", r)
	}
	r := c.after("/", 12, 100)
	if !r.hit || fmt.Sprint(revs(r.evs)) != "[13 14 15 16]" || r.last != 16 {
		t.Fatalf("after 12 = %+v", r)
	}
	if r := c.after("/a/", 12, 100); fmt.Sprint(revs(r.evs)) != "[14 16]" {
		t.Fatalf("by prefix = %v", revs(r.evs))
	}
	if r := c.after("/", 12, 2); fmt.Sprint(revs(r.evs)) != "[13 14]" || r.last != 14 {
		t.Fatalf("limited = %+v", r)
	}
	if r := c.after("/", 20, 100); !r.hit || r.last != 20 || len(r.evs) != 0 {
		t.Fatalf("a revision past the cache = %+v", r)
	}
	// a gap restarts the cache at the event
	c.add([]Event{cacheEvent(30, "/a", 1)}, 0)
	if r := c.after("/", 16, 100); r.hit {
		t.Fatalf("across a gap: %+v", r)
	}
	if r := c.after("/", 29, 100); fmt.Sprint(revs(r.evs)) != "[30]" {
		t.Fatalf("after the gap = %+v", r)
	}
	// compaction
	c.add(nil, 29)
	if r := c.after("/", 28, 100); r.compacted != 29 {
		t.Fatalf("compacted = %+v", r)
	}
	c.reset(40, 35)
	if r := c.after("/", 40, 100); !r.hit || len(r.evs) != 0 {
		t.Fatalf("after reset = %+v", r)
	}
	if r := c.after("/", 34, 100); r.compacted != 35 {
		t.Fatalf("after reset, compacted = %+v", r)
	}
}

func TestWatchCacheBytes(t *testing.T) {
	c := newWatchCache(0, 0, 100, 10)
	for rev := int64(1); rev <= 5; rev++ {
		c.add([]Event{cacheEvent(rev, "/k", 3)}, 0) // 5 bytes each
	}
	if r := c.after("/", 2, 100); r.hit {
		t.Fatalf("evicted by bytes, served: %+v", r)
	}
	if r := c.after("/", 3, 100); !r.hit || fmt.Sprint(revs(r.evs)) != "[4 5]" || c.bytes != 10 {
		t.Fatalf("bounded by bytes: %+v, %d bytes", r, c.bytes)
	}
	c.add([]Event{cacheEvent(6, "/k", 50)}, 0) // larger than the bound: kept alone
	if r := c.after("/", 5, 100); !r.hit || fmt.Sprint(revs(r.evs)) != "[6]" || c.n != 1 {
		t.Fatalf("a large event: %+v", r)
	}
}

// A watch from a revision the cache no longer holds reads the log, then
// goes on from the cache.
func TestWatchFromLog(t *testing.T) {
	s, _ := open(t)
	s.cache = newWatchCache(0, 0, 4, 1<<20)
	for i := range 10 {
		must(t)(s.Create(fmt.Sprintf("/k%d", i), []byte("v")))
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := s.Watch(ctx, "/", 1)
	if err != nil {
		t.Fatal(err)
	}
	for rev := int64(2); rev <= 10; rev++ {
		if ev := next(t, ch); ev.KV.ModRevision != rev {
			t.Fatalf("event %d = %+v", rev, ev)
		}
	}
	must(t)(s.Create("/k10", []byte("v")))
	if ev := next(t, ch); ev.KV.ModRevision != 11 || ev.Type != Added {
		t.Fatalf("live event = %+v", ev)
	}
	// a watch whose revision the cache's compaction passed ends
	if err := s.Compact(5); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.eventsSince("/", 3); !errors.Is(err, ErrCompacted) {
		t.Fatalf("lagging watch: %v", err)
	}
}

// Concurrent writes commit in groups, each at its own revision, and the
// watches see them in revision order.
func TestGroupCommit(t *testing.T) {
	s, _ := open(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := s.Watch(ctx, "/", 0)
	if err != nil {
		t.Fatal(err)
	}
	const writers, each = 20, 10
	must(t)(s.Create("/shared", []byte("0")))
	var wg sync.WaitGroup
	conflicts := make(chan error, writers*each)
	for w := range writers {
		wg.Go(func() {
			for i := range each {
				if _, err := s.Create(fmt.Sprintf("/w%d/%d", w, i), []byte("v")); err != nil {
					t.Error(err)
				}
				// every writer updates one key from revision 1: one wins
				if _, err := s.Update("/shared", []byte("x"), 1); err != nil {
					conflicts <- err
				}
			}
		})
	}
	wg.Wait()
	close(conflicts)
	n := 0
	for err := range conflicts {
		if !errors.Is(err, ErrConflict) {
			t.Fatal(err)
		}
		n++
	}
	if n != writers*each-1 {
		t.Fatalf("conflicts = %d", n)
	}
	want := int64(1 + writers*each + 1)
	if rev, _ := s.Revision(); rev != want {
		t.Fatalf("revision = %d, want %d", rev, want)
	}
	for rev := int64(1); rev <= want; rev++ {
		if ev := next(t, ch); ev.KV.ModRevision != rev {
			t.Fatalf("event %d = %+v", rev, ev)
		}
	}
}

func TestApplyBatch(t *testing.T) {
	s, _ := open(t)
	res, err := s.ApplyBatch([]ApplyEntry{
		{Index: 1, Cmd: &Command{Op: OpCreate, Key: "/a", Value: []byte("1")}},
		{Index: 2},
		{Index: 3, Cmd: &Command{Op: OpCreate, Key: "/a"}},
		{Index: 4, Cmd: &Command{Op: OpUpdate, Key: "/a", Value: []byte("2"), Expect: 1}},
		{Index: 4, Cmd: &Command{Op: OpDelete, Key: "/a"}},
		{Index: 5, Cmd: &Command{Op: OpCompact, Rev: 9}},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []error{nil, nil, ErrExists, nil, ErrApplied, ErrFutureRevision}
	for i, w := range want {
		if (w == nil) != (res[i].Err == nil) || (w != nil && !errors.Is(res[i].Err, w)) {
			t.Errorf("entry %d: %v, want %v", i, res[i].Err, w)
		}
	}
	if res[3].KV.ModRevision != 2 || string(res[3].KV.Value) != "2" {
		t.Fatalf("update = %+v", res[3].KV)
	}
	if n, _ := s.Applied(); n != 5 {
		t.Fatalf("applied = %d", n)
	}
	if _, err := s.ApplyBatch([]ApplyEntry{{Index: 0}}); err == nil {
		t.Fatal("index 0 applied")
	}
}

func TestWriteAfterClose(t *testing.T) {
	s, _ := open(t)
	s.Close()
	if _, err := s.Create("/a", nil); !errors.Is(err, ErrClosed) {
		t.Fatalf("create after close: %v", err)
	}
	if err := s.Compact(1); !errors.Is(err, ErrClosed) {
		t.Fatalf("compact after close: %v", err)
	}
	if _, err := s.Apply(1, Command{Op: OpCreate, Key: "/a"}); !errors.Is(err, ErrClosed) {
		t.Fatalf("apply after close: %v", err)
	}
	if err := s.MarkApplied(1); !errors.Is(err, ErrClosed) {
		t.Fatalf("mark after close: %v", err)
	}
}
