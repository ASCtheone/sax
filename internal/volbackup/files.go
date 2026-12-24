package volbackup

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"
)

// stampFormat is a backup's UTC time in its file name: sortable as text.
const stampFormat = "20060102T150405Z"

// Ext is a compose backup's extension.
const Ext = ".tar.gz"

// FileName is volume's backup file name for time t: VOLUME-<UTC>.tar.gz.
func FileName(volume string, t time.Time) string {
	return volume + "-" + t.UTC().Format(stampFormat) + Ext
}

// WriteFileAtomic writes path through a temporary file in the same
// directory, readable by its owner only, and renames it into place only
// once fill succeeded and the data is on disk. A failure leaves no file.
func WriteFileAtomic(path string, fill func(io.Writer) error) (err error) {
	dir, base := filepath.Split(path)
	if dir == "" {
		dir = "."
	}
	f, err := os.CreateTemp(dir, "."+base+".tmp-*")
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	if err := fill(f); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	syncDir(dir)
	return nil
}

// syncDir makes a rename durable where the OS allows it.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}

// Backups lists volume's backups in dir, oldest first. Only names
// FileName makes count: another volume whose name starts the same way
// (db and db-old) is never mixed in.
func Backups(dir, volume string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list backups: %w", err)
	}
	re := regexp.MustCompile(`^` + regexp.QuoteMeta(volume) + `-\d{8}T\d{6}Z` + regexp.QuoteMeta(Ext) + `$`)
	var out []string
	for _, e := range entries {
		if e.Type().IsRegular() && re.MatchString(e.Name()) {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

// Prune removes all but the newest keep backups of volume in dir and
// returns the paths it removed. keep < 1 keeps everything.
func Prune(dir, volume string, keep int) ([]string, error) {
	if keep < 1 {
		return nil, nil
	}
	names, err := Backups(dir, volume)
	if err != nil || len(names) <= keep {
		return nil, err
	}
	var removed []string
	for _, n := range names[:len(names)-keep] {
		p := filepath.Join(dir, n)
		if err := os.Remove(p); err != nil {
			return removed, fmt.Errorf("prune %s: %w", p, err)
		}
		removed = append(removed, p)
	}
	return removed, nil
}
