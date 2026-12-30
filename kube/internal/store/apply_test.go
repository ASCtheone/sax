package store

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestApply(t *testing.T) {
	s, _ := open(t)
	kv, err := s.Apply(1, Command{Op: OpCreate, Key: "/a", Value: []byte("1")})
	if err != nil || kv.ModRevision != 1 {
		t.Fatalf("create = %+v %v", kv, err)
	}
	if _, err := s.Apply(1, Command{Op: OpUpdate, Key: "/a", Value: []byte("x")}); !errors.Is(err, ErrApplied) {
		t.Fatalf("replayed index: %v", err)
	}
	if _, err := s.Apply(2, Command{Op: OpUpdate, Key: "/a", Value: []byte("2"), Expect: 9}); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflict: %v", err)
	}
	if n, _ := s.Applied(); n != 2 {
		t.Fatalf("a refused write still applies its index: applied = %d", n)
	}
	if _, err := s.Apply(3, Command{Op: OpUpdate, Key: "/a", Value: []byte("2"), Expect: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(4, Command{Op: OpCreate, Key: "/b"}); err != nil {
		t.Fatal(err)
	}
	if kv, err := s.Apply(5, Command{Op: OpDelete, Key: "/b"}); err != nil || kv.ModRevision != 4 {
		t.Fatalf("delete = %+v %v", kv, err)
	}
	if _, err := s.Apply(6, Command{Op: OpCompact, Rev: 3}); err != nil {
		t.Fatal(err)
	}
	if c, _ := s.CompactRevision(); c != 3 {
		t.Fatalf("compacted to %d", c)
	}
	for i, c := range []Command{{Op: "chmod", Key: "/a"}, {Op: OpCreate}} {
		if _, err := s.Apply(uint64(7+i), c); err == nil {
			t.Fatalf("%+v: no error", c)
		}
	}
	if n, _ := s.Applied(); n != 8 {
		t.Fatalf("applied = %d", n)
	}
	if err := s.MarkApplied(9); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkApplied(9); !errors.Is(err, ErrApplied) {
		t.Fatalf("marked twice: %v", err)
	}
	if _, err := s.Apply(0, Command{Op: OpCreate, Key: "/c"}); err == nil {
		t.Fatal("index 0 applied")
	}
	if kv, _ := s.Get("/a"); string(kv.Value) != "2" {
		t.Fatalf("/a = %q", kv.Value)
	}
	// unreplicated writes leave the index alone
	if _, err := s.Create("/d", nil); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.Applied(); n != 9 {
		t.Fatalf("applied after a local write = %d", n)
	}
}

func TestReplace(t *testing.T) {
	src, _ := open(t)
	for i, k := range []string{"/a", "/b", "/c"} {
		if _, err := src.Apply(uint64(i+1), Command{Op: OpCreate, Key: k, Value: []byte(k)}); err != nil {
			t.Fatal(err)
		}
	}
	var snap bytes.Buffer
	if _, err := src.Backup(&snap); err != nil {
		t.Fatal(err)
	}

	s, _ := open(t)
	if _, err := s.Apply(1, Command{Op: OpCreate, Key: "/a", Value: []byte("/a")}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := s.Watch(ctx, "/", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Replace(bytes.NewReader(snap.Bytes())); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"/b", "/c"} {
		select {
		case ev := <-ch:
			if ev.Err != nil || ev.KV.Key != want || ev.Type != Added {
				t.Fatalf("event = %+v, want %s added", ev, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no event for %s", want)
		}
	}
	if n, _ := s.Applied(); n != 3 {
		t.Fatalf("applied = %d", n)
	}
	if err := s.Replace(strings.NewReader("not a store")); err == nil {
		t.Fatal("replaced with garbage")
	}
	if kv, err := s.Get("/c"); err != nil || string(kv.Value) != "/c" {
		t.Fatalf("after a refused replace: %+v %v", kv, err)
	}
}
