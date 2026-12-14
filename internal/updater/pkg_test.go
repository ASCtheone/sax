package updater

import (
	"os"
	"path/filepath"
	"testing"
)

func TestIsPkgInstall(t *testing.T) {
	receipts := t.TempDir()
	if isPkgInstall("/usr/local/sax/bin/sax", receipts) {
		t.Error("no receipt")
	}
	if err := os.WriteFile(filepath.Join(receipts, PkgID+".plist"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if !isPkgInstall("/usr/local/sax/bin/sax", receipts) {
		t.Error("receipt and the pkg's path")
	}
	if isPkgInstall("/usr/local/bin/sax", receipts) {
		t.Error("a sax copied into /usr/local/bin is not the pkg's (its link resolves into /usr/local/sax)")
	}
	if isPkgInstall("/Users/me/.local/bin/sax", receipts) {
		t.Error("another copy of sax is not the pkg's")
	}
}
