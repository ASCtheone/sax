package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// dataLink is the link to a volume's current files, as kubelet's atomic
// writer names it: each file the pod sees is a link through it.
const dataLink = "..data"

// writeAtomic makes dir hold files (paths in it), as kubelet's atomic
// writer does for ConfigMap, Secret, projected and downward API volumes:
// the files go into a new timestamped directory, ..data is switched to it
// in one rename, and each top-level name is a link through ..data, so a
// running container that mounts dir sees all the new files at once.
// gid, if not negative, owns them (a pod's fsGroup).
func writeAtomic(dir string, files map[string]file, gid int) error {
	ts, err := os.MkdirTemp(dir, time.Now().UTC().Format("..2006_01_02_15_04_05."))
	if err != nil {
		return fmt.Errorf("atomic write: %w", err)
	}
	if err := os.Chmod(ts, 0o755); err != nil {
		return fmt.Errorf("atomic write: %w", err)
	}
	top := map[string]bool{}
	for name, f := range files {
		if err := writeFile(ts, name, f, gid); err != nil {
			_ = os.RemoveAll(ts)
			return err
		}
		top[strings.SplitN(filepath.ToSlash(name), "/", 2)[0]] = true
	}
	old, _ := os.Readlink(filepath.Join(dir, dataLink))
	tmp := filepath.Join(dir, "..data_tmp")
	_ = os.Remove(tmp)
	if err := os.Symlink(filepath.Base(ts), tmp); err != nil {
		_ = os.RemoveAll(ts)
		return fmt.Errorf("atomic write: %w", err)
	}
	if err := os.Rename(tmp, filepath.Join(dir, dataLink)); err != nil {
		_ = os.RemoveAll(ts)
		return fmt.Errorf("atomic write: %w", err)
	}
	if err := linkTop(dir, top); err != nil {
		return err
	}
	if old != "" && old != filepath.Base(ts) && strings.HasPrefix(old, "..") && !strings.Contains(old, "/") {
		return os.RemoveAll(filepath.Join(dir, old))
	}
	return nil
}

// writeFile writes f at name under root, with its directories.
func writeFile(root, name string, f file, gid int) error {
	p := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return fmt.Errorf("atomic write %s: %w", name, err)
	}
	mode := os.FileMode(f.mode & 0o777)
	if err := os.WriteFile(p, f.data, mode); err != nil {
		return fmt.Errorf("atomic write %s: %w", name, err)
	}
	if gid >= 0 {
		if err := os.Lchown(p, -1, gid); err != nil {
			return fmt.Errorf("atomic write %s: %w", name, err)
		}
	}
	if err := os.Chmod(p, mode); err != nil { // past the umask
		return fmt.Errorf("atomic write %s: %w", name, err)
	}
	return nil
}

// linkTop makes each name in top a link through ..data, and removes
// what else is in dir but the writer's own entries (old files, of an
// earlier fill or of keys gone since).
func linkTop(dir string, top map[string]bool) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("atomic write: %w", err)
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, "..") {
			continue
		}
		if top[name] {
			if target, err := os.Readlink(filepath.Join(dir, name)); err == nil && target == filepath.Join(dataLink, name) {
				delete(top, name) // linked already
				continue
			}
		}
		if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
			return fmt.Errorf("atomic write: %w", err)
		}
	}
	for name := range top {
		if err := os.Symlink(filepath.Join(dataLink, name), filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrExist) {
			return fmt.Errorf("atomic write: %w", err)
		}
	}
	return nil
}
