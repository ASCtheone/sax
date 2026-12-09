package machine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStateString(t *testing.T) {
	if Running.String() != "running" || Stopped.String() != "stopped" {
		t.Fatal("state names")
	}
}

func TestTail(t *testing.T) {
	p := filepath.Join(t.TempDir(), "log")
	if err := os.WriteFile(p, []byte("1\n2\n3\n4\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := tail(p, 2); got != "3\n4" {
		t.Fatalf("tail = %q", got)
	}
	if got := tail(filepath.Join(t.TempDir(), "none"), 2); !strings.Contains(got, "no none") {
		t.Fatalf("tail of missing file = %q", got)
	}
}

func TestAssetsDirDefault(t *testing.T) {
	got := AssetsDir(func(string) string { return "" })
	if !strings.HasSuffix(got, filepath.Join(".sax", "machine")) {
		t.Fatalf("AssetsDir = %q", got)
	}
}

func TestListWithoutRoot(t *testing.T) {
	m := &Manager{Root: filepath.Join(t.TempDir(), "missing")}
	list, err := m.List()
	if err != nil || len(list) != 0 {
		t.Fatalf("List = %v %v", list, err)
	}
}

func TestListSkipsJunk(t *testing.T) {
	m := &Manager{Root: t.TempDir()}
	for _, d := range []string{"ok", "Not_Valid"} {
		if err := os.MkdirAll(filepath.Join(m.Root, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(m.Root, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	list, err := m.List()
	if err != nil || len(list) != 1 || list[0].Name != "ok" {
		t.Fatalf("List = %+v %v", list, err)
	}
}

func TestBadFilesAreErrors(t *testing.T) {
	m := &Manager{Root: t.TempDir()}
	if _, err := m.Status("Bad"); err == nil {
		t.Fatal("bad name accepted")
	}
	dir := m.Dir("broken")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, configFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Status("broken"); err == nil {
		t.Fatal("corrupt config accepted")
	}
	if err := os.Remove(filepath.Join(dir, configFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, statusFile), []byte("nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Status("broken"); err == nil {
		t.Fatal("corrupt status accepted")
	}
}

func TestNewManager(t *testing.T) {
	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(m.Root, filepath.Join(".sax", "machines")) || m.Home == "" {
		t.Fatalf("NewManager = %+v", m)
	}
}
