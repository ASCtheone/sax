package binfmt

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLines(t *testing.T) {
	r := Rosetta("/run/rosetta")
	want := `:rosetta:M:0:\x7fELF\x02\x01\x01\x00\x00\x00\x00\x00\x00\x00\x00\x00\x02\x00\x3e\x00:` +
		`\xff\xff\xff\xff\xff\xfe\xfe\x00\xff\xff\xff\xff\xff\xff\xff\xff\xfe\xff\xff\xff:/run/rosetta/rosetta:CF`
	if r.Line() != want {
		t.Fatalf("rosetta line = %s", r.Line())
	}
	if l := QEMU("/q", false)[0].Line(); !strings.HasSuffix(l, ":/q/qemu-i386:PCF") {
		t.Fatalf("qemu line = %s", l)
	}
	if q := QEMU("/q", false); len(q) != 5 || q[0].Name != "qemu-i386" {
		t.Fatalf("qemu without x86-64 = %v", q)
	}
	all := QEMU("/q", true)
	if len(all) != 6 || all[0].Interpreter != "/q/qemu-x86_64" {
		t.Fatalf("qemu = %v", all)
	}
	for _, e := range append(all, r) {
		// magic and mask are 20 bytes each (e_ident, e_type, e_machine)
		if n, m := decodedLen(e.Magic), decodedLen(e.Mask); n != 20 || m != 20 {
			t.Errorf("%s: magic %d bytes, mask %d", e.Name, n, m)
		}
		if strings.Count(e.Line(), ":") != 7 {
			t.Errorf("%s: %s", e.Name, e.Line())
		}
	}
}

func TestRegister(t *testing.T) {
	bin, mnt := t.TempDir(), t.TempDir()
	for _, n := range []string{"qemu-arm", "qemu-i386"} {
		if err := os.WriteFile(filepath.Join(bin, n), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	reg := filepath.Join(mnt, "register")
	if err := os.WriteFile(reg, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mnt, "qemu-i386"), nil, 0o644); err != nil { // already registered
		t.Fatal(err)
	}
	done, err := Register(mnt, QEMU(bin, true))
	if err != nil {
		t.Fatal(err)
	}
	if len(done) != 2 || done[0].Name != "qemu-i386" || done[1].Name != "qemu-arm" {
		t.Fatalf("done = %v", done)
	}
	b, _ := os.ReadFile(reg)
	if !strings.HasPrefix(string(b), ":qemu-arm:M:0:") { // only the new one was written
		t.Fatalf("register got %q", b)
	}
	// no register file: an error naming the emulator
	if _, err := Register(t.TempDir(), QEMU(bin, false)); err == nil || !strings.Contains(err.Error(), "qemu-arm") {
		t.Fatalf("missing mount = %v", err)
	}
}

// decodedLen is the byte length of a \x-escaped string (\x7fELF is 4).
func decodedLen(s string) int {
	n := strings.Count(s, `\x`)
	return n + len(s) - 4*n
}

func TestQEMUFor(t *testing.T) {
	names := func(es []Emulator) map[string]bool {
		m := map[string]bool{}
		for _, e := range es {
			m[e.Name] = true
		}
		return m
	}
	arm := names(QEMUFor("arm64", "/q", true))
	if !arm["qemu-x86_64"] || !arm["qemu-i386"] || arm["qemu-aarch64"] {
		t.Fatalf("arm64 host: %v", arm)
	}
	amd := names(QEMUFor("amd64", "/q", true))
	// an x86-64 host runs x86-64 and i386 binaries itself
	if amd["qemu-x86_64"] || amd["qemu-i386"] || !amd["qemu-aarch64"] || !amd["qemu-arm"] {
		t.Fatalf("amd64 host: %v", amd)
	}
	for _, e := range QEMUFor("amd64", "/q", true) {
		if e.Name == "qemu-aarch64" && e.Interpreter != "/q/qemu-aarch64" {
			t.Fatalf("interpreter %s", e.Interpreter)
		}
	}
}
