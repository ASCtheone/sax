package updater

import (
	"os"
	"path/filepath"
)

// PkgID is the Mac installer package's identifier.
const PkgID = "io.github.asctheone.sax"

// PkgUpgradeHint is what a pkg install runs instead of `sax update`: the
// pkg also holds the container machine's helper and engine, which a new
// sax binary alone would leave behind.
const PkgUpgradeHint = "install the new sax-*.pkg from https://github.com/ASCtheone/sax/releases/latest"

// pkgBin is where the pkg installs sax (/usr/local/bin/sax links to it).
const pkgBin = "/usr/local/sax/bin/sax"

// PkgManaged reports whether the running sax is the one the Mac pkg
// installed.
func PkgManaged() bool {
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return isPkgInstall(exe, "/var/db/receipts")
}

func isPkgInstall(exe, receipts string) bool {
	if exe != pkgBin {
		return false
	}
	_, err := os.Stat(filepath.Join(receipts, PkgID+".plist"))
	return err == nil
}
