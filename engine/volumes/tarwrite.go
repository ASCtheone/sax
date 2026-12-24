package volumes

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path"
)

// writeTar writes the tree under dir to tw: the directory itself as
// "./", then every entry by its slash path. Owners, modes, times,
// symlinks, hard links and (on Linux) extended attributes are kept.
// Every access goes through an os.Root, so a symlink a container swaps
// in can never make it read outside dir.
func writeTar(dir string, tw *tar.Writer) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open volume data: %w", err)
	}
	defer root.Close()
	tb := tarball{root: root, tw: tw, links: map[fileID]string{}}
	return fs.WalkDir(root.FS(), ".", func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("walk %s: %w", p, err)
		}
		return tb.add(p)
	})
}

// tarball is one export in progress.
type tarball struct {
	root  *os.Root
	tw    *tar.Writer
	links map[fileID]string // a hard-linked file's first name
}

// add writes the entry at slash path p.
func (t tarball) add(p string) error {
	fi, err := t.root.Lstat(p)
	if err != nil {
		return fmt.Errorf("stat %s: %w", p, err)
	}
	if fi.Mode()&fs.ModeSocket != 0 {
		log.Printf("volume export: skipping socket %s", p)
		return nil // a tar can't hold one; it means nothing once the process is gone
	}
	var target string
	if fi.Mode()&fs.ModeSymlink != 0 {
		if target, err = t.root.Readlink(p); err != nil {
			return fmt.Errorf("read link %s: %w", p, err)
		}
	}
	hdr, err := tar.FileInfoHeader(fi, target)
	if err != nil {
		return fmt.Errorf("%s: %w", p, err)
	}
	hdr.Name, hdr.Uname, hdr.Gname = entryName(p, fi.IsDir()), "", ""
	hdr.Format = tar.FormatPAX // sub-second times, long names, xattrs
	if fi.Mode().IsRegular() {
		if first, ok := t.firstLink(fi, hdr.Name); ok {
			hdr.Typeflag, hdr.Linkname, hdr.Size = tar.TypeLink, first, 0
			return t.tw.WriteHeader(hdr)
		}
		return t.addFile(p, hdr)
	}
	if fi.IsDir() {
		hdr.PAXRecords = t.xattrsOf(p)
	}
	if err := t.tw.WriteHeader(hdr); err != nil {
		return fmt.Errorf("write %s: %w", p, err)
	}
	return nil
}

// firstLink is the name a file with more than one link was first written
// under; the first time, it remembers name.
func (t tarball) firstLink(fi fs.FileInfo, name string) (string, bool) {
	id, ok := idOf(fi)
	if !ok {
		return "", false
	}
	if first, seen := t.links[id]; seen {
		return first, true
	}
	t.links[id] = name
	return "", false
}

// addFile writes a regular file's header and exactly hdr.Size bytes.
func (t tarball) addFile(p string, hdr *tar.Header) error {
	f, err := t.root.Open(p)
	if err != nil {
		return fmt.Errorf("open %s: %w", p, err)
	}
	defer f.Close()
	hdr.PAXRecords = xattrRecords(f)
	if err := t.tw.WriteHeader(hdr); err != nil {
		return fmt.Errorf("write %s: %w", p, err)
	}
	n, err := io.CopyN(t.tw, f, hdr.Size)
	if errors.Is(err, io.EOF) {
		return fmt.Errorf("%s shrank from %d to %d bytes while it was read (back up with the containers paused)", p, hdr.Size, n)
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", p, err)
	}
	return nil
}

// xattrsOf is a directory's extended attributes as PAX records.
func (t tarball) xattrsOf(p string) map[string]string {
	f, err := t.root.Open(p)
	if err != nil {
		return nil
	}
	defer f.Close()
	return xattrRecords(f)
}

// entryName is p's name in the tar: "./" for the volume's root, a
// trailing slash for directories.
func entryName(p string, dir bool) string {
	switch {
	case p == ".":
		return "./"
	case dir:
		return path.Clean(p) + "/"
	}
	return path.Clean(p)
}

// fileID identifies a file across its hard links.
type fileID struct{ dev, ino uint64 }
