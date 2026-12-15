package updater

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLinuxPkgHint(t *testing.T) {
	dpkg := t.TempDir()
	if err := os.WriteFile(filepath.Join(dpkg, "sax.list"), []byte("/usr/bin/sax\n/usr/bin/sxp\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "sax.list"), []byte("/usr/share/doc/sax\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rpmOwns := func(string) bool { return true }
	rpmNone := func(string) bool { return false }
	tests := []struct {
		name, exe, dpkg string
		rpm             func(string) bool
		want            string
	}{
		{"deb", "/usr/bin/sax", dpkg, rpmNone, DebUpgradeCommand},
		{"rpm", "/usr/bin/sax", t.TempDir(), rpmOwns, RpmUpgradeCommand},
		{"deb wins", "/usr/bin/sax", dpkg, rpmOwns, DebUpgradeCommand},
		{"not packaged", "/usr/bin/sax", t.TempDir(), rpmNone, ""},
		{"dpkg lists other files", "/usr/bin/sax", other, rpmNone, ""},
		{"elsewhere", "/usr/local/bin/sax", dpkg, rpmOwns, ""},
		{"home", "/home/u/.local/bin/sax", dpkg, rpmOwns, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := linuxPkgHint(tt.exe, tt.dpkg, tt.rpm); got != tt.want {
				t.Errorf("linuxPkgHint = %q, want %q", got, tt.want)
			}
		})
	}
}
