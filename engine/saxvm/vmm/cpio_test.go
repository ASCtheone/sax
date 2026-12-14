package vmm

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// readCpio parses a newc archive into name -> (mode, data).
func readCpio(t *testing.T, b []byte) map[string][2]any {
	t.Helper()
	out := map[string][2]any{}
	for off := 0; ; {
		h := string(b[off : off+110])
		if h[:6] != "070701" {
			t.Fatalf("bad magic at %d", off)
		}
		field := func(i int) int {
			v, err := strconv.ParseUint(h[6+8*i:14+8*i], 16, 32)
			if err != nil {
				t.Fatal(err)
			}
			return int(v)
		}
		mode, size, nlen := field(1), field(6), field(11)
		name := string(b[off+110 : off+110+nlen-1])
		off = align(off + 110 + nlen)
		data := b[off : off+size]
		off = align(off + size)
		if name == "TRAILER!!!" {
			return out
		}
		out[name] = [2]any{mode, string(data)}
	}
}

func align(n int) int { return (n + 3) &^ 3 }

func TestWriteInitrd(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteInitrd(&buf, []byte("agent!")); err != nil {
		t.Fatal(err)
	}
	got := readCpio(t, buf.Bytes())
	if e := got["init"]; e[0] != 0o100755 || e[1] != "agent!" {
		t.Fatalf("init %v", e)
	}
	for _, d := range initrdDirs {
		if got[d][0] != 0o040755 {
			t.Errorf("dir %s: %v", d, got[d])
		}
	}
}

func TestInitrdCached(t *testing.T) {
	dir := t.TempDir()
	agent := filepath.Join(dir, "agent")
	if err := os.WriteFile(agent, []byte("v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(dir, "cache")
	p1, err := Initrd(cache, agent)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := Initrd(cache, agent)
	if err != nil || p1 != p2 {
		t.Fatalf("second build %q %v", p2, err)
	}
	_ = os.WriteFile(agent, []byte("v2"), 0o755)
	p3, err := Initrd(cache, agent)
	if err != nil || p3 == p1 {
		t.Fatalf("new agent kept the old initrd: %q %v", p3, err)
	}
	if _, err := Initrd(cache, filepath.Join(dir, "missing")); err == nil {
		t.Fatal("missing agent accepted")
	}
}
