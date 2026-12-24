package volumes

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
)

// ImportReport is what an import restored.
type ImportReport struct {
	Entries int // files, directories and links written
	Skipped int // devices and FIFOs, which a volume import doesn't make
}

// errUnsafe marks an archive that tries to write outside the volume or
// isn't a tar: the client's fault, not the engine's.
var errUnsafe = errors.New("refused archive")

// decompress is r, gunzipped when it starts with gzip's magic number.
func decompress(r io.Reader) (io.Reader, error) {
	br := bufio.NewReader(r)
	magic, err := br.Peek(2)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("read archive: %w", err)
	}
	if len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		zr, err := gzip.NewReader(br)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", errUnsafe, err)
		}
		return zr, nil
	}
	return br, nil
}

// extractTar unpacks the tar (gzipped or not) into dir. Every write goes
// through an os.Root: names with "..", absolute names, and links or
// symlinks that would lead a later entry outside dir are refused.
func extractTar(dir string, r io.Reader) (ImportReport, error) {
	data, err := decompress(r)
	if err != nil {
		return ImportReport{}, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return ImportReport{}, fmt.Errorf("open import directory: %w", err)
	}
	defer root.Close()
	x := extractor{root: root}
	tr := tar.NewReader(data)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return x.report, fmt.Errorf("%w: read tar: %v", errUnsafe, err)
		}
		if err := x.entry(hdr, tr); err != nil {
			return x.report, err
		}
	}
	return x.report, x.finishDirs()
}

// extractor is one import in progress.
type extractor struct {
	root   *os.Root
	report ImportReport
	dirs   []*tar.Header // their modes and times are set last
}

func (x *extractor) entry(hdr *tar.Header, content io.Reader) error {
	name, err := entryPath(hdr.Name)
	if err != nil {
		return err
	}
	if name != "." {
		if err := x.root.MkdirAll(path.Dir(name), 0o755); err != nil {
			return x.refused(name, err)
		}
	}
	switch hdr.Typeflag {
	case tar.TypeDir:
		err = x.dir(name, hdr)
	case tar.TypeReg:
		err = x.file(name, hdr, content)
	case tar.TypeSymlink:
		err = x.symlink(name, hdr)
	case tar.TypeLink:
		err = x.hardlink(name, hdr)
	default: // devices, FIFOs, and types this importer doesn't know
		x.report.Skipped++
		return nil
	}
	if err != nil {
		return err
	}
	x.report.Entries++
	return nil
}

func (x *extractor) dir(name string, hdr *tar.Header) error {
	if name != "." {
		if err := x.root.Mkdir(name, 0o700); err != nil && !x.isDir(name) {
			return x.refused(name, err)
		}
	}
	clone := *hdr
	clone.Name = name
	x.dirs = append(x.dirs, &clone)
	if len(hdr.PAXRecords) > 0 {
		if f, err := x.root.Open(name); err == nil {
			setXattrs(f, hdr.PAXRecords)
			f.Close()
		}
	}
	return x.chown(name, hdr)
}

func (x *extractor) file(name string, hdr *tar.Header, content io.Reader) error {
	if err := x.clear(name); err != nil {
		return err
	}
	f, err := x.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return x.refused(name, err)
	}
	if _, err := io.Copy(f, content); err != nil {
		f.Close()
		return fmt.Errorf("%w: write %s: %v", errUnsafe, name, err)
	}
	setXattrs(f, hdr.PAXRecords)
	if err := f.Close(); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	if err := x.chown(name, hdr); err != nil {
		return err
	}
	return x.modeAndTimes(name, hdr)
}

// symlink makes the link as it was, whatever its target: the root keeps
// later entries from following it out of the volume.
func (x *extractor) symlink(name string, hdr *tar.Header) error {
	if err := x.clear(name); err != nil {
		return err
	}
	if err := x.root.Symlink(hdr.Linkname, name); err != nil {
		return x.refused(name, err)
	}
	return x.chown(name, hdr)
}

func (x *extractor) hardlink(name string, hdr *tar.Header) error {
	target, err := entryPath(hdr.Linkname)
	if err != nil {
		return err
	}
	if err := x.clear(name); err != nil {
		return err
	}
	if err := x.root.Link(target, name); err != nil {
		return x.refused(name, err)
	}
	return nil
}

// clear removes what a repeated entry would replace.
func (x *extractor) clear(name string) error {
	if err := x.root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return x.refused(name, err)
	}
	return nil
}

// chown gives name the entry's owner, unless it already has it (so an
// unprivileged engine can restore its own files).
func (x *extractor) chown(name string, hdr *tar.Header) error {
	fi, err := x.root.Lstat(name)
	if err != nil {
		return fmt.Errorf("stat %s: %w", name, err)
	}
	uid, gid, ok := ownerOf(fi)
	if !ok || (uid == hdr.Uid && gid == hdr.Gid) {
		return nil
	}
	if err := x.root.Lchown(name, hdr.Uid, hdr.Gid); err != nil {
		return fmt.Errorf("set the owner of %s to %d:%d: %w", name, hdr.Uid, hdr.Gid, err)
	}
	return nil
}

// modeAndTimes sets permissions (with setuid, setgid and sticky, after
// the owner, which clears them) and times.
func (x *extractor) modeAndTimes(name string, hdr *tar.Header) error {
	mode := hdr.FileInfo().Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
	if err := x.root.Chmod(name, mode); err != nil {
		return fmt.Errorf("chmod %s: %w", name, err)
	}
	atime := hdr.AccessTime
	if atime.IsZero() {
		atime = hdr.ModTime
	}
	if err := x.root.Chtimes(name, atime, hdr.ModTime); err != nil {
		return fmt.Errorf("set times of %s: %w", name, err)
	}
	return nil
}

// finishDirs sets the directories' modes and times, deepest first, once
// nothing more is written into them.
func (x *extractor) finishDirs() error {
	for _, hdr := range slices.Backward(x.dirs) {
		if err := x.modeAndTimes(hdr.Name, hdr); err != nil {
			return err
		}
	}
	return nil
}

func (x *extractor) isDir(name string) bool {
	fi, err := x.root.Lstat(name)
	return err == nil && fi.IsDir()
}

// refused explains an error the root returned: most often a path that
// leads out of the volume through a symlink.
func (x *extractor) refused(name string, err error) error {
	return fmt.Errorf("%w: %s: %v", errUnsafe, name, err)
}

// entryPath is a tar name as a path in the volume ("." for its root). An
// absolute name or one with a ".." element is refused, not cleaned up.
func entryPath(name string) (string, error) {
	trimmed := strings.TrimRight(name, "/")
	switch {
	case name == "":
		return "", fmt.Errorf("%w: an entry has no name", errUnsafe)
	case trimmed == "" || strings.HasPrefix(name, "/"):
		return "", fmt.Errorf("%w: %q is an absolute path", errUnsafe, name)
	case strings.ContainsRune(name, 0):
		return "", fmt.Errorf("%w: %q has a NUL", errUnsafe, name)
	}
	if slices.Contains(strings.Split(trimmed, "/"), "..") {
		return "", fmt.Errorf("%w: %q leaves the volume", errUnsafe, name)
	}
	return path.Clean(trimmed), nil
}
