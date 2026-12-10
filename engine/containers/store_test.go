package containers

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"

	"github.com/asc/sax/engine/errs"
)

const (
	id1 = "aaaa1111bbbb2222cccc3333dddd4444eeee5555ffff6666aaaa7777bbbb8888"
	id2 = "aaab9999bbbb2222cccc3333dddd4444eeee5555ffff6666aaaa7777bbbb8888"
)

func rec(id, name string, created time.Time) Record {
	return Record{ID: id, Name: name, Created: created, Config: container.Config{Image: "alpine"},
		State: State{Status: container.StateCreated}}
}

func TestStoreAddGetPersist(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Unix(100, 0).UTC()
	if err := s.Add(rec(id1, "web", t0)); err != nil {
		t.Fatal(err)
	}
	if err := s.Add(rec(id2, "db", t0.Add(time.Second))); err != nil {
		t.Fatal(err)
	}
	if err := s.Add(rec("cccc"+id1[4:], "web", t0)); !strings.Contains(errString(err), `The container name "/web" is already in use`) || errs.Status(err) != 409 {
		t.Fatalf("duplicate name = %v", err)
	}
	for _, ref := range []string{id1, "web", "/web", "aaaa1", id1[:12]} {
		r, err := s.Get(ref)
		if err != nil || r.ID != id1 {
			t.Fatalf("Get(%q) = %v %v", ref, r.ID, err)
		}
	}
	if _, err := s.Get("aaa"); errs.Status(err) != 400 && !errs.IsNotFound(err) {
		t.Fatalf("ambiguous prefix = %v", err)
	}
	if _, err := s.Get("nope"); !errs.IsNotFound(err) || !strings.Contains(err.Error(), "No such container: nope") {
		t.Fatalf("missing = %v", err)
	}
	list := s.List()
	if len(list) != 2 || list[0].ID != id2 {
		t.Fatalf("list newest first = %+v", list)
	}
	s2, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := s2.Get("db"); err != nil || r.Created != t0.Add(time.Second) {
		t.Fatalf("reload = %+v %v", r, err)
	}
	if fi, err := os.Stat(filepath.Join(dir, id1, recordFile)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("record file = %v %v", fi, err)
	}
}

func TestStoreUpdateRenameRemove(t *testing.T) {
	s, _ := OpenStore(t.TempDir())
	_ = s.Add(rec(id1, "web", time.Now()))
	_ = s.Add(rec(id2, "db", time.Now()))
	got, err := s.Update(id1, func(r Record) Record {
		r.State.Status = container.StateRunning
		return r
	})
	if err != nil || got.State.Status != container.StateRunning {
		t.Fatalf("update = %+v %v", got, err)
	}
	before, _ := s.Get(id1)
	before.State.Status = container.StateDead // a copy: must not leak back
	if r, _ := s.Get(id1); r.State.Status != container.StateRunning {
		t.Fatal("Get must return a copy")
	}
	if err := s.Rename(id1, "db"); errs.Status(err) != 409 {
		t.Fatalf("rename to taken = %v", err)
	}
	if err := s.Rename(id1, "front"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get("web"); !errs.IsNotFound(err) {
		t.Fatal("old name still resolves")
	}
	if err := s.Remove(id1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get("front"); !errs.IsNotFound(err) {
		t.Fatal("removed container still resolves")
	}
	if _, err := os.Stat(s.Dir(id1)); !os.IsNotExist(err) {
		t.Fatal("container dir not removed")
	}
	if _, err := s.Update(id1, func(r Record) Record { return r }); !errs.IsNotFound(err) {
		t.Fatal("update of removed container")
	}
}

func TestOpenStoreSkipsBroken(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "junk"), 0o700)
	_ = os.WriteFile(filepath.Join(dir, "junk", recordFile), []byte("{"), 0o600)
	s, err := OpenStore(dir)
	if err != nil || len(s.List()) != 0 {
		t.Fatalf("broken record = %v %v", s.List(), err)
	}
}

func TestValidName(t *testing.T) {
	for in, ok := range map[string]bool{"web": true, "/web": true, "a.b_c-1": true, "": false, "-x": false, "a b": false, "a/b": false} {
		if got := validName(in); got != ok {
			t.Errorf("validName(%q) = %v", in, got)
		}
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
