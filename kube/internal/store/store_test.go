package store

import (
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	bolt "go.etcd.io/bbolt"
)

func open(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "k.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

// must(t)(s.Create(...)) is the KeyValue, failing t on an error.
func must(t *testing.T) func(KeyValue, error) KeyValue {
	return func(kv KeyValue, err error) KeyValue {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return kv
	}
}

func TestWrites(t *testing.T) {
	s, _ := open(t)
	a := must(t)(s.Create("/pods/a", []byte("1")))
	if !reflect.DeepEqual(a, KeyValue{Key: "/pods/a", Value: []byte("1"), CreateRevision: 1, ModRevision: 1}) {
		t.Fatalf("create = %+v", a)
	}
	a2 := must(t)(s.Update("/pods/a", []byte("2"), 1))
	if a2.CreateRevision != 1 || a2.ModRevision != 2 || string(a2.Value) != "2" {
		t.Fatalf("update = %+v", a2)
	}
	a3 := must(t)(s.Update("/pods/a", []byte("3"), 0)) // unconditional
	if a3.ModRevision != 3 {
		t.Fatalf("update any = %+v", a3)
	}
	cases := []struct {
		name string
		op   func() error
		want error
	}{
		{"create existing", func() error { _, err := s.Create("/pods/a", nil); return err }, ErrExists},
		{"update stale", func() error { _, err := s.Update("/pods/a", nil, 2); return err }, ErrConflict},
		{"update missing", func() error { _, err := s.Update("/pods/b", nil, 0); return err }, ErrNotFound},
		{"delete stale", func() error { _, err := s.Delete("/pods/a", 1); return err }, ErrConflict},
		{"delete missing", func() error { _, err := s.Delete("/pods/b", 0); return err }, ErrNotFound},
		{"get missing", func() error { _, err := s.Get("/pods/b"); return err }, ErrNotFound},
	}
	for _, c := range cases {
		if err := c.op(); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
	if _, err := s.Create("", nil); err == nil {
		t.Error("empty key accepted")
	}
	// failed writes take no revision
	if rev, _ := s.Revision(); rev != 3 {
		t.Fatalf("revision %d after failed writes", rev)
	}
	got := must(t)(s.Get("/pods/a"))
	if !reflect.DeepEqual(got, a3) {
		t.Fatalf("get = %+v, want %+v", got, a3)
	}
	del := must(t)(s.Delete("/pods/a", 3))
	if string(del.Value) != "3" || del.ModRevision != 4 || del.CreateRevision != 1 {
		t.Fatalf("delete = %+v", del)
	}
	if _, err := s.Get("/pods/a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get deleted: %v", err)
	}
	// a key created again starts a new life
	again := must(t)(s.Create("/pods/a", []byte("new")))
	if again.CreateRevision != 5 || again.ModRevision != 5 {
		t.Fatalf("recreate = %+v", again)
	}
}

func TestPersists(t *testing.T) {
	s, path := open(t)
	must(t)(s.Create("/a", []byte("x")))
	must(t)(s.Update("/a", []byte("y"), 0))
	if err := s.Compact(1); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil { // twice is fine
		t.Fatal(err)
	}
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	rev, _ := s2.Revision()
	compact, _ := s2.CompactRevision()
	if rev != 2 || compact != 1 {
		t.Fatalf("reopened at %d, compacted %d", rev, compact)
	}
	if kv := must(t)(s2.Create("/b", nil)); kv.ModRevision != 3 {
		t.Fatalf("next revision after reopen = %d", kv.ModRevision)
	}
}

func TestOpenErrors(t *testing.T) {
	if _, err := Open(filepath.Join(t.TempDir(), "missing", "k.db")); err == nil {
		t.Error("opened in a missing directory")
	}
}

func TestRecord(t *testing.T) {
	for _, r := range []record{
		{key: "/a", value: []byte("v"), createRev: 7},
		{key: "/b", createRev: 1 << 40, deleted: true},
		{key: "/c", value: []byte{}, createRev: 1},
	} {
		got, err := decodeRecord(r.encode())
		if err != nil || got.key != r.key || string(got.value) != string(r.value) || got.createRev != r.createRev || got.deleted != r.deleted {
			t.Errorf("round trip %+v = %+v, %v", r, got, err)
		}
	}
	for _, b := range [][]byte{nil, {2}, {0}, {0, 1}, {0, 1, 5, 'a'}, {0, 0xff}} {
		if _, err := decodeRecord(b); !errors.Is(err, errCorrupt) {
			t.Errorf("decode %x: %v", b, err)
		}
	}
	if _, err := revOf([]byte{1}); err == nil {
		t.Error("short revision accepted")
	}
}

// corrupt overwrites the log record at rev.
func corrupt(t *testing.T, s *Store, rev int64) {
	t.Helper()
	err := s.db.Update(func(tx *bolt.Tx) error { return tx.Bucket(logBucket).Put(revBytes(rev), []byte{9}) })
	if err != nil {
		t.Fatal(err)
	}
}

func TestCorruptLog(t *testing.T) {
	s, _ := open(t)
	must(t)(s.Create("/a", []byte("1")))
	must(t)(s.Create("/b", []byte("1")))
	corrupt(t, s, 1)
	checks := map[string]error{}
	_, checks["get"] = s.Get("/a")
	_, checks["update"] = s.Update("/a", nil, 0)
	_, checks["list"] = s.List("/", ListOptions{})
	_, checks["list at"] = s.List("/", ListOptions{Revision: 1})
	checks["compact"] = s.Compact(2)
	for name, err := range checks {
		if !errors.Is(err, errCorrupt) {
			t.Errorf("%s: %v, want corrupt", name, err)
		}
	}
}
