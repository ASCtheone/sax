package store

import (
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	bolt "go.etcd.io/bbolt"
)

// Backup writes a consistent copy of the store to w, while it is in use;
// the copy is a store file Restore takes.
func (s *Store) Backup(w io.Writer) (int64, error) {
	var n int64
	err := s.view(func(tx *bolt.Tx) error {
		var err error
		n, err = tx.WriteTo(w)
		return err
	})
	if err != nil {
		return n, fmt.Errorf("back the store up: %w", err)
	}
	return n, nil
}

// Check is whether file is a store, and its revision.
func Check(file string) (int64, error) {
	db, err := bolt.Open(file, 0o400, &bolt.Options{ReadOnly: true, Timeout: openTimeout})
	if err != nil {
		return 0, fmt.Errorf("%s isn't a store: %w", file, err)
	}
	defer db.Close()
	var rev int64
	err = db.View(func(tx *bolt.Tx) error {
		for _, b := range [][]byte{logBucket, indexBucket, metaBucket} {
			if tx.Bucket(b) == nil {
				return fmt.Errorf("%s isn't a store: no %s bucket", file, b)
			}
		}
		rev = metaInt(tx, revKey)
		return nil
	})
	return rev, err
}

// Restore replaces the store at path, which must not be open, with the
// backup. As etcd's restore with --bump-revision and --mark-compacted,
// the revision then goes past both the backup's and the replaced store's
// and history up to it is compacted, so clients that knew a later
// revision relist instead of watching from one that no longer means
// what it did. The replaced store is kept beside it; its name returned.
func Restore(backup, path string) (kept string, rev int64, err error) {
	from, err := Check(backup)
	if err != nil {
		return "", 0, err
	}
	var old int64
	if _, err := os.Stat(path); err == nil {
		s, err := Open(path)
		if err != nil {
			return "", 0, fmt.Errorf("%w (is the server still running? stop it first)", err)
		}
		old, err = s.Revision()
		s.Close()
		if err != nil {
			return "", 0, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", 0, err
	}
	tmp := path + ".restoring"
	if err := copyFile(backup, tmp); err != nil {
		return "", 0, err
	}
	defer os.Remove(tmp) // gone after the rename, unless that fails
	rev = max(from, old) + 1
	if err := bump(tmp, rev); err != nil {
		return "", 0, err
	}
	if old > 0 || fileExists(path) {
		kept = fmt.Sprintf("%s.before-restore-%d", path, time.Now().Unix())
		if err := os.Rename(path, kept); err != nil {
			return "", 0, err
		}
	}
	if err := os.Rename(tmp, path); err != nil {
		return kept, 0, err
	}
	return kept, rev, nil
}

// bump sets the store's revision to rev and compacts to it.
func bump(file string, rev int64) error {
	s, err := Open(file)
	if err != nil {
		return err
	}
	defer s.Close()
	err = s.db.Update(func(tx *bolt.Tx) error {
		// a new Raft log applies from its first entry
		if err := tx.Bucket(metaBucket).Delete(appliedKey); err != nil {
			return err
		}
		return putMetaInt(tx, revKey, rev)
	})
	if err != nil {
		return err
	}
	return s.Compact(rev)
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
