package updater

import (
	"os"
	"path/filepath"
	"strings"
)

// HomebrewUpgradeCommand is what Homebrew users run instead of `sax update`.
const HomebrewUpgradeCommand = "brew upgrade sax"

// HomebrewManaged reports whether the running sax binary was installed by
// Homebrew. Self-updating such a binary would desync brew's Cellar metadata.
func HomebrewManaged() bool {
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	return isHomebrewPath(exe)
}

// isHomebrewPath reports whether p looks like <prefix>/Cellar/<formula>/<version>/...
func isHomebrewPath(p string) bool {
	i := strings.LastIndex(p, "/Cellar/")
	if i < 0 {
		return false
	}
	parts := strings.SplitN(p[i+len("/Cellar/"):], "/", 3)
	return len(parts) == 3 && parts[0] != "" && parts[1] != "" && parts[2] != ""
}
