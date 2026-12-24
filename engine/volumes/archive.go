package volumes

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/asc/sax/engine/errs"
)

// Backup and restore of a volume's data as a tar. An import unpacks into
// a staging directory next to the data and swaps it in only once the
// whole archive is in, so a broken or refused archive leaves the volume
// as it was.

// Operations a claim names.
const (
	OpExport = "exported"
	OpImport = "restored"
)

const (
	stagingDir = dataDir + ".import" // an import in progress
	oldDir     = dataDir + ".old"    // the data an import replaces
)

// Claim marks the volume busy with op until release is called: another
// export or import, or a removal, is refused meanwhile.
func (s *Store) Claim(name, op string) (release func(), err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.vols[name]; !ok {
		return nil, errs.NotFound(fmt.Sprintf("get %s: no such volume", name))
	}
	if cur, ok := s.busy[name]; ok {
		return nil, errs.Conflict(fmt.Sprintf("volume %s is being %s", name, cur))
	}
	s.busy = withBusy(s.busy, name, op)
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.busy = withoutBusy(s.busy, name)
	}, nil
}

// Busy is the operation holding the volume's claim, or "".
func (s *Store) Busy(name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.busy[name]
}

// Export writes the volume's data as a tar, gzipped if asked. Call it
// with the volume claimed (OpExport).
func (s *Store) Export(name string, w io.Writer, compress bool) error {
	if s.Busy(name) != OpExport {
		return fmt.Errorf("export %s: the volume is not claimed for export", name)
	}
	var zw *gzip.Writer
	if compress {
		zw = gzip.NewWriter(w)
		w = zw
	}
	tw := tar.NewWriter(w)
	if err := writeTar(s.Path(name), tw); err != nil {
		return fmt.Errorf("export %s: %w", name, err)
	}
	if err := tw.Close(); err != nil {
		return fmt.Errorf("export %s: %w", name, err)
	}
	if zw != nil {
		if err := zw.Close(); err != nil {
			return fmt.Errorf("export %s: %w", name, err)
		}
	}
	return nil
}

// Import fills the volume from a tar (gzipped or not). A volume with data
// is refused unless replace. Call it with the volume claimed (OpImport).
func (s *Store) Import(name string, r io.Reader, replace bool) (ImportReport, error) {
	if s.Busy(name) != OpImport {
		return ImportReport{}, fmt.Errorf("import %s: the volume is not claimed for import", name)
	}
	vdir := filepath.Join(s.dir, name)
	if err := recoverSwap(vdir); err != nil {
		return ImportReport{}, fmt.Errorf("import %s: %w", name, err)
	}
	data := s.Path(name)
	if !replace {
		if empty, err := isEmptyDir(data); err != nil {
			return ImportReport{}, fmt.Errorf("import %s: %w", name, err)
		} else if !empty {
			return ImportReport{}, errs.Conflict(fmt.Sprintf("volume %s is not empty: restore with replace to overwrite it", name))
		}
	}
	staging := filepath.Join(vdir, stagingDir)
	if err := newStaging(staging, data); err != nil {
		return ImportReport{}, fmt.Errorf("import %s: %w", name, err)
	}
	rep, err := extractTar(staging, r)
	if err == nil {
		err = swapIn(vdir)
	}
	if err != nil {
		_ = os.RemoveAll(staging)
		if errors.Is(err, errUnsafe) {
			return rep, errs.Invalid(fmt.Sprintf("import %s: %v", name, err))
		}
		return rep, fmt.Errorf("import %s: %w", name, err)
	}
	return rep, nil
}

// newStaging makes an empty staging directory with the data directory's
// owner and mode: a tar without a "./" entry keeps them.
func newStaging(staging, data string) error {
	if err := os.RemoveAll(staging); err != nil {
		return err
	}
	fi, err := os.Lstat(data)
	if err != nil {
		return err
	}
	if err := os.Mkdir(staging, 0o700); err != nil {
		return err
	}
	if uid, gid, ok := ownerOf(fi); ok {
		if err := os.Lchown(staging, uid, gid); err != nil {
			return err
		}
	}
	return os.Chmod(staging, fi.Mode().Perm())
}

// swapIn makes the staging directory the volume's data, then removes the
// old data.
func swapIn(vdir string) error {
	data, staging, old := filepath.Join(vdir, dataDir), filepath.Join(vdir, stagingDir), filepath.Join(vdir, oldDir)
	if err := os.RemoveAll(old); err != nil {
		return err
	}
	if err := os.Rename(data, old); err != nil {
		return err
	}
	if err := os.Rename(staging, data); err != nil {
		if rerr := os.Rename(old, data); rerr != nil {
			return errors.Join(err, rerr)
		}
		return err
	}
	return os.RemoveAll(old)
}

// recoverSwap finishes what a crash during swapIn left: the old data back
// if the new never arrived, and no leftovers.
func recoverSwap(vdir string) error {
	data, old := filepath.Join(vdir, dataDir), filepath.Join(vdir, oldDir)
	if _, err := os.Lstat(data); errors.Is(err, fs.ErrNotExist) {
		if _, oerr := os.Lstat(old); oerr == nil {
			if err := os.Rename(old, data); err != nil {
				return fmt.Errorf("restore interrupted import: %w", err)
			}
		}
	}
	if err := os.RemoveAll(old); err != nil {
		return err
	}
	return os.RemoveAll(filepath.Join(vdir, stagingDir))
}

func isEmptyDir(dir string) (bool, error) {
	f, err := os.Open(dir)
	if err != nil {
		return false, err
	}
	defer f.Close()
	names, err := f.Readdirnames(1)
	if errors.Is(err, io.EOF) {
		return true, nil
	}
	return len(names) == 0, err
}

func withBusy(m map[string]string, name, op string) map[string]string {
	out := make(map[string]string, len(m)+1)
	for k, v := range m {
		out[k] = v
	}
	out[name] = op
	return out
}

func withoutBusy(m map[string]string, name string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		if k != name {
			out[k] = v
		}
	}
	return out
}
