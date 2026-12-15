package modules

import (
	"fmt"
	"os"
	"path/filepath"
)

// lockModules holds ~/.sax/modules/.lock until the returned func runs, so
// two sxp -i never install and prune at once.
func lockModules(home string) (func(), error) {
	root := modulesRoot(home)
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(root, ".lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := lockFile(f); err != nil {
		f.Close()
		return nil, fmt.Errorf("lock %s: %w", f.Name(), err)
	}
	return func() {
		unlockFile(f)
		f.Close()
	}, nil
}
