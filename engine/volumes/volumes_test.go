package volumes

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asc/sax/engine/errs"
)

func TestCreateGetRemovePersist(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	v, err := s.Create("data", map[string]string{"a": "1"}, nil)
	if err != nil || v.Name != "data" || v.Anonymous() || v.Created.IsZero() {
		t.Fatalf("create = %+v %v", v, err)
	}
	if fi, err := os.Stat(s.Path("data")); err != nil || !fi.IsDir() {
		t.Fatalf("data dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(s.Path("data"), "f"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if n := s.Size("data"); n != 5 {
		t.Fatalf("size = %d", n)
	}
	again, err := s.Create("data", map[string]string{"b": "2"}, nil)
	if err != nil || again.Labels["a"] != "1" || again.Created != v.Created {
		t.Fatalf("create again = %+v %v", again, err)
	}
	anon, err := s.Create("", nil, nil)
	if err != nil || len(anon.Name) != 64 || !anon.Anonymous() {
		t.Fatalf("anonymous = %+v %v", anon, err)
	}
	// reopen: both volumes persist
	s2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if l := s2.List(); len(l) != 2 {
		t.Fatalf("reopened = %+v", l)
	}
	if got, err := s2.Get("data"); err != nil || got.Labels["a"] != "1" {
		t.Fatalf("get = %+v %v", got, err)
	}
	if err := s2.Remove("data"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "data")); !os.IsNotExist(err) {
		t.Fatalf("data left behind: %v", err)
	}
	if _, err := s2.Get("data"); !errs.IsNotFound(err) || !strings.Contains(err.Error(), "no such volume") {
		t.Fatalf("get removed = %v", err)
	}
	if err := s2.Remove("data"); !errs.IsNotFound(err) {
		t.Fatalf("remove twice = %v", err)
	}
}

func TestCreateValidation(t *testing.T) {
	s, _ := Open(t.TempDir())
	for _, bad := range []string{"a", "-x", "a/b", "has space", "../up"} {
		if _, err := s.Create(bad, nil, nil); errs.Status(err) != 400 {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if _, err := s.Create("ok", nil, map[string]string{"type": "nfs"}); errs.Status(err) != 400 {
		t.Fatalf("driver options = %v", err)
	}
}

func TestOpenSkipsJunk(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "half", "_data"), 0o755)
	_ = os.MkdirAll(filepath.Join(dir, "bad"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "bad", metaFile), []byte("{"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "file"), nil, 0o600)
	s, err := Open(dir)
	if err != nil || len(s.List()) != 0 {
		t.Fatalf("open = %+v %v", s.List(), err)
	}
}
