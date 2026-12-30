package agent

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// A volume's archive is a tar of its directory's contents, gzipped or
// not: the root is ".", the rest relative to it. Owners, modes, times and
// symbolic links are kept; devices and FIFOs are left out.

// writeArchive writes dir's tree to w as a tar (gzipped if gz), and is the
// number of entries.
func writeArchive(dir string, w io.Writer, gz bool) (int, error) {
	out := w
	var zw *gzip.Writer
	if gz {
		zw = gzip.NewWriter(w)
		out = zw
	}
	tw := tar.NewWriter(out)
	n := 0
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		mode := info.Mode()
		if !mode.IsRegular() && !mode.IsDir() && mode&fs.ModeSymlink == 0 {
			return nil // devices, FIFOs, sockets
		}
		link := ""
		if mode&fs.ModeSymlink != 0 {
			if link, err = os.Readlink(p); err != nil {
				return err
			}
		}
		h, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		h.Name = filepath.ToSlash(rel)
		if mode.IsDir() {
			h.Name += "/"
		}
		h.Uname, h.Gname = "", ""
		h.Format = tar.FormatPAX
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		n++
		if !mode.IsRegular() {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		// a file that grows meanwhile is cut at its size when listed
		if _, err := io.CopyN(tw, f, h.Size); err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		return nil
	})
	if err != nil {
		return n, err
	}
	if err := tw.Close(); err != nil {
		return n, err
	}
	if zw != nil {
		return n, zw.Close()
	}
	return n, nil
}

// archiveReader is r's tar stream, gunzipped if it starts like gzip.
func archiveReader(r io.Reader) (io.Reader, error) {
	br := &peekReader{r: r}
	head, err := br.peek(2)
	if err != nil {
		return nil, fmt.Errorf("the archive is empty or unreadable: %w", err)
	}
	if head[0] == 0x1f && head[1] == 0x8b {
		return gzip.NewReader(br)
	}
	return br, nil
}

// restoreReport is what extracting an archive wrote.
type restoreReport struct {
	Entries int `json:"entries"`
	Skipped int `json:"skipped"` // devices and FIFOs
}

// extractArchive extracts a volume's archive into dir, which must exist
// and be empty, and never writes outside it.
func extractArchive(r io.Reader, dir string) (restoreReport, error) {
	var rep restoreReport
	ar, err := archiveReader(r)
	if err != nil {
		return rep, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return rep, err
	}
	defer root.Close()
	tr := tar.NewReader(ar)
	type dirTimes struct {
		name string
		t    time.Time
	}
	var dirs []dirTimes // set last: writing into a directory changes its time
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return rep, fmt.Errorf("the archive broke off after %d entries: %w", rep.Entries, err)
		}
		name, err := entryName(h.Name)
		if err != nil {
			return rep, err
		}
		done, err := extractEntry(root, tr, h, name)
		if err != nil {
			return rep, fmt.Errorf("%s: %w", h.Name, err)
		}
		if !done {
			rep.Skipped++
			continue
		}
		rep.Entries++
		if h.Typeflag == tar.TypeDir {
			dirs = append(dirs, dirTimes{name, h.ModTime})
		}
	}
	if rep.Entries == 0 {
		return rep, errors.New("the archive is empty: it doesn't even hold the volume's root")
	}
	if _, err := io.Copy(io.Discard, ar); err != nil {
		return rep, fmt.Errorf("the archive's end is damaged: %w", err)
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		_ = root.Chtimes(dirs[i].name, dirs[i].t, dirs[i].t)
	}
	return rep, nil
}

// entryName is an entry's path inside the root: relative, with no "..".
func entryName(n string) (string, error) {
	n = strings.TrimSuffix(n, "/")
	if n == "" || n == "." {
		return ".", nil
	}
	if path.IsAbs(n) {
		return "", fmt.Errorf("%q is absolute", n)
	}
	for _, part := range strings.Split(n, "/") {
		if part == ".." {
			return "", fmt.Errorf("%q leaves the volume", n)
		}
	}
	return path.Clean(n), nil
}

// extractEntry writes one entry; false: a kind it doesn't make.
func extractEntry(root *os.Root, tr io.Reader, h *tar.Header, name string) (bool, error) {
	mode := h.FileInfo().Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
	if dir := path.Dir(name); dir != "." && h.Typeflag != tar.TypeDir {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return false, err
		}
	}
	switch h.Typeflag {
	case tar.TypeDir:
		if name != "." {
			if err := root.MkdirAll(name, 0o700); err != nil {
				return false, err
			}
		}
	case tar.TypeReg:
		f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return false, err
		}
		_, err = io.Copy(f, tr)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return false, err
		}
	case tar.TypeSymlink:
		if err := root.Symlink(h.Linkname, name); err != nil {
			return false, err
		}
		_ = root.Lchown(name, h.Uid, h.Gid)
		return true, nil
	case tar.TypeLink:
		target, err := entryName(h.Linkname)
		if err != nil {
			return false, err
		}
		return true, root.Link(target, name)
	default:
		return false, nil
	}
	_ = root.Lchown(name, h.Uid, h.Gid) // as root; not otherwise
	if err := root.Chmod(name, mode); err != nil {
		return false, err
	}
	if h.Typeflag == tar.TypeReg {
		_ = root.Chtimes(name, h.ModTime, h.ModTime)
	}
	return true, nil
}

// peekReader lets the first bytes be read twice.
type peekReader struct {
	r   io.Reader
	buf []byte
}

func (p *peekReader) peek(n int) ([]byte, error) {
	for len(p.buf) < n {
		b := make([]byte, n-len(p.buf))
		k, err := p.r.Read(b)
		p.buf = append(p.buf, b[:k]...)
		if err != nil {
			if len(p.buf) >= n {
				break
			}
			return nil, err
		}
	}
	return p.buf[:n], nil
}

func (p *peekReader) Read(b []byte) (int, error) {
	if len(p.buf) > 0 {
		n := copy(b, p.buf)
		p.buf = p.buf[n:]
		return n, nil
	}
	return p.r.Read(b)
}
