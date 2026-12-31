package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"
)

func next(t *testing.T, ch <-chan Event) Event {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatal("watch closed")
		}
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
	}
	return Event{}
}

func say(ev Event) string {
	return fmt.Sprintf("%s %s=%s@%d", ev.Type, ev.KV.Key, ev.KV.Value, ev.KV.ModRevision)
}

func closed(t *testing.T, ch <-chan Event) {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if ok {
			t.Fatalf("event after the end: %+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watch not closed")
	}
}

func TestWatchReplayThenFollow(t *testing.T) {
	s := history(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := s.Watch(ctx, "/pods/", 1)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for range 4 {
		got = append(got, say(next(t, ch)))
	}
	want := []string{"ADDED /pods/b=1@2", "MODIFIED /pods/a=2@4", "DELETED /pods/b=1@5", "ADDED /pods/c=1@6"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("replay = %v", got)
	}
	must(t)(s.Create("/svc/b", nil)) // another prefix: not sent
	must(t)(s.Update("/pods/c", []byte("2"), 6))
	if ev := say(next(t, ch)); ev != "MODIFIED /pods/c=2@8" {
		t.Fatalf("live = %s", ev)
	}
	cancel()
	closed(t, ch)
}

func TestWatchFromNow(t *testing.T) {
	s := history(t)
	ch, err := s.Watch(context.Background(), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	must(t)(s.Delete("/svc/a", 0))
	if ev := say(next(t, ch)); ev != "DELETED /svc/a=1@7" {
		t.Fatalf("from now = %s", ev)
	}
	// Close ends the watch
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	closed(t, ch)
	if _, err := s.Watch(context.Background(), "", 0); !errors.Is(err, ErrClosed) {
		t.Fatalf("watch after close: %v", err)
	}
}

// A watch longer than a batch gets every event, in order, while writes
// go on.
func TestWatchManyEvents(t *testing.T) {
	s, _ := open(t)
	ch, err := s.Watch(context.Background(), "/k", 0)
	if err != nil {
		t.Fatal(err)
	}
	const n = 3*watchBatch + 7
	go func() {
		for i := range n {
			s.Create(fmt.Sprintf("/k%04d", i), nil)
		}
	}()
	for i := range n {
		ev := next(t, ch)
		if ev.Err != nil || ev.KV.ModRevision != int64(i+1) || ev.Type != Added {
			t.Fatalf("event %d = %+v", i, ev)
		}
	}
}

func TestWatchCompacted(t *testing.T) {
	s := history(t)
	if err := s.Compact(4); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Watch(context.Background(), "", 3); !errors.Is(err, ErrCompacted) {
		t.Fatalf("watch from a compacted revision: %v", err)
	}
	// from the compacted revision itself: the changes after it are there
	ch, err := s.Watch(context.Background(), "", 4)
	if err != nil {
		t.Fatal(err)
	}
	if ev := say(next(t, ch)); ev != "DELETED /pods/b=1@5" {
		t.Fatalf("after compaction = %s", ev)
	}
	// a watch that lags behind a compaction can't read on (it then ends
	// with the error, as TestWatchCorrupt's does)
	if _, _, err := s.eventsAfter("", 3); !errors.Is(err, ErrCompacted) {
		t.Fatalf("lagging watch: %v", err)
	}
}

func TestWatchCorrupt(t *testing.T) {
	s := history(t)
	corrupt(t, s, 3)
	rev, _ := s.Revision()
	s.cache.reset(rev, 0) // as after a restart: the watch reads the log
	ch, err := s.Watch(context.Background(), "/", 2)
	if err != nil {
		t.Fatal(err)
	}
	if ev := next(t, ch); !errors.Is(ev.Err, errCorrupt) {
		t.Fatalf("corrupt log: %+v", ev)
	}
	closed(t, ch)
}

func TestEventType(t *testing.T) {
	for typ, want := range map[EventType]string{Added: "ADDED", Modified: "MODIFIED", Deleted: "DELETED", 9: "EventType(9)"} {
		if typ.String() != want {
			t.Errorf("%d = %s", typ, typ)
		}
	}
}
