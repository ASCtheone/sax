package store

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBackupRestore(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"/a", "/b", "/c"} {
		if _, err := s.Create(k, []byte(k)); err != nil {
			t.Fatal(err)
		}
	}
	var buf bytes.Buffer
	if _, err := s.Backup(&buf); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(dir, "backup.db")
	if err := os.WriteFile(backup, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	// later changes, lost by the restore
	if _, err := s.Delete("/a", 0); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if _, err := s.Update("/b", []byte("later"), 0); err != nil {
			t.Fatal(err)
		}
	}
	if rev, err := Check(backup); err != nil || rev != 3 {
		t.Fatalf("check: %d %v", rev, err)
	}
	// not while it is open
	if _, _, err := Restore(backup, path); err == nil || !strings.Contains(err.Error(), "stop it first") {
		t.Fatalf("restore over an open store: %v", err)
	}
	s.Close()
	kept, rev, err := Restore(backup, path)
	if err != nil {
		t.Fatal(err)
	}
	if rev != 10 || !strings.Contains(kept, ".before-restore-") {
		t.Fatalf("rev %d, kept %q", rev, kept)
	}
	if r, err := Check(kept); err != nil || r != 9 {
		t.Fatalf("kept store at %d: %v", r, err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if kv, err := s.Get("/a"); err != nil || string(kv.Value) != "/a" {
		t.Fatalf("/a: %v %v", kv, err)
	}
	if kv, _ := s.Get("/b"); string(kv.Value) != "/b" {
		t.Fatalf("/b is %q", kv.Value)
	}
	if r, _ := s.Revision(); r != 10 {
		t.Fatalf("revision %d", r)
	}
	// a client that knew revision 9 relists: history before 10 is gone
	if _, err := s.Watch(context.Background(), "/", 9); !errors.Is(err, ErrCompacted) {
		t.Fatalf("watch from 9: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ch, err := s.Watch(ctx, "/", 10)
	if err != nil {
		t.Fatal(err)
	}
	if kv, err := s.Create("/d", nil); err != nil || kv.ModRevision != 11 {
		t.Fatalf("write after restore: %v %v", kv, err)
	}
	if ev := <-ch; ev.KV.Key != "/d" {
		t.Fatalf("event %+v", ev)
	}
	// restoring into a new place, and what isn't a backup
	fresh := filepath.Join(dir, "new", "store.db")
	os.MkdirAll(filepath.Dir(fresh), 0o700)
	if kept, rev, err := Restore(backup, fresh); err != nil || kept != "" || rev != 4 {
		t.Fatalf("fresh: %q %d %v", kept, rev, err)
	}
	junk := filepath.Join(dir, "junk")
	os.WriteFile(junk, []byte("not a store"), 0o600)
	if _, _, err := Restore(junk, fresh); err == nil {
		t.Fatal("restored junk")
	}
}
