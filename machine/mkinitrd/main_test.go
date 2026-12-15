package main

import (
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

type cpioEntry struct {
	mode uint64
	data string
}

// readCpio parses a gzip'd newc archive into its entries by name.
func readCpio(t *testing.T, file string) map[string]cpioEntry {
	t.Helper()
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(gz)
	if err != nil {
		t.Fatal(err)
	}
	field := func(off, i int) uint64 {
		v, err := strconv.ParseUint(string(b[off+6+8*i:off+14+8*i]), 16, 64)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	align := func(n int) int { return (n + 3) &^ 3 }
	out := map[string]cpioEntry{}
	for off := 0; off < len(b); {
		if string(b[off:off+6]) != "070701" {
			t.Fatalf("bad magic at %d", off)
		}
		mode, size, nameLen := field(off, 1), int(field(off, 6)), int(field(off, 11))
		name := string(b[off+110 : off+110+nameLen-1])
		data := align(off + 110 + nameLen)
		if name == "TRAILER!!!" {
			break
		}
		out[name] = cpioEntry{mode, string(b[data : data+size])}
		off = align(data + size)
	}
	return out
}

func TestWriteFilesAndSymlinks(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "sax-init")
	if err := os.WriteFile(src, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "initrd.gz")
	err := write(out, map[string]bool{"bin": true}, map[string]string{"init": src, "bin/sax-init": "@/init"})
	if err != nil {
		t.Fatal(err)
	}
	got := readCpio(t, out)
	if e := got["init"]; e.mode != modeFile|0o755 || e.data != "binary" {
		t.Errorf("init = %o %q", e.mode, e.data)
	}
	if e := got["bin/sax-init"]; e.mode != modeLink|0o777 || e.data != "/init" {
		t.Errorf("bin/sax-init = %o %q, want a symlink to /init", e.mode, e.data)
	}
	if e, ok := got["dev/console"]; !ok || e.mode != modeChr|0o600 {
		t.Errorf("dev/console = %+v, %v", e, ok)
	}
	if e := got["bin"]; e.mode != modeDir|0o755 {
		t.Errorf("bin = %o", e.mode)
	}
}

func TestWriteMissingSource(t *testing.T) {
	dir := t.TempDir()
	if err := write(filepath.Join(dir, "x.gz"), nil, map[string]string{"init": filepath.Join(dir, "nope")}); err == nil {
		t.Error("wrote an initrd with a missing file")
	}
}
