package modules

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/asc/sax/internal/updater"
)

// ReleaseBase is where sax releases are downloaded from.
const ReleaseBase = "https://github.com/ASCtheone/sax/releases"

// maxManifest bounds modules.json and its signature.
const maxManifest = 1 << 20

// maxUnpacked bounds what one module archive may unpack to.
const maxUnpacked = 4 << 30

// Installer downloads and installs modules into ~/.sax/modules.
type Installer struct {
	Home     string // the user's home directory
	Platform string // GOOS-GOARCH
	Keys     []ed25519.PublicKey
	Base     string       // ReleaseBase, or a test server
	Client   *http.Client // nil: a client with a 30 minute timeout
	Progress io.Writer    // nil: quiet
	// InstallPkg installs a downloaded Mac pkg whose sha256 (hex) is sum;
	// set when the core came from the pkg, which updates by installing the
	// release's new pkg.
	InstallPkg func(ctx context.Context, pkg, sum string) error
}

func (in Installer) client() *http.Client {
	if in.Client != nil {
		return in.Client
	}
	return &http.Client{Timeout: 30 * time.Minute}
}

func (in Installer) progress() io.Writer {
	if in.Progress == nil {
		return io.Discard
	}
	return in.Progress
}

// manifestURL is the release file name of version ("latest" for the
// newest release).
func (in Installer) manifestURL(version, name string) string {
	if version == "latest" {
		return in.Base + "/latest/download/" + name
	}
	return in.Base + "/download/" + version + "/" + name
}

// FetchManifest downloads and verifies version's manifest ("latest": the
// newest release's): modules.json, with extra-modules.json's modules
// added when the release has one.
func (in Installer) FetchManifest(ctx context.Context, version string) (Manifest, error) {
	m, err := in.fetchSigned(ctx, version, ManifestName, SignatureName)
	if err != nil {
		return Manifest{}, err
	}
	extra, err := in.fetchSigned(ctx, version, ExtraName, ExtraSignatureName)
	switch {
	case errors.Is(err, errMissing):
		return m, nil // a release from before extra-modules.json
	case err != nil:
		return Manifest{}, err
	case extra.Version != m.Version:
		return m, nil // "latest" changed between the downloads
	}
	for name, platforms := range extra.Modules {
		if _, ok := m.Modules[name]; !ok {
			m.Modules[name] = platforms
		}
	}
	return m, nil
}

// errMissing is a release file that isn't there.
var errMissing = errors.New("not found")

// fetchSigned downloads and verifies version's signed list file, with its
// signature sigFile.
func (in Installer) fetchSigned(ctx context.Context, version, file, sigFile string) (Manifest, error) {
	data, err := in.get(ctx, in.manifestURL(version, file), maxManifest)
	if err != nil {
		return Manifest{}, err
	}
	sig, err := in.get(ctx, in.manifestURL(version, sigFile), maxManifest)
	if err != nil {
		return Manifest{}, err
	}
	m, err := VerifyManifest(data, sig, in.Keys)
	if err != nil {
		return Manifest{}, err
	}
	if version != "latest" && m.Version != version {
		return Manifest{}, fmt.Errorf("%s of %s says version %s", file, version, m.Version)
	}
	return m, nil
}

// get downloads url whole, up to limit bytes.
func (in Installer) get(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := in.client().Do(req)
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("download %s: %s: %w", url, resp.Status, errMissing)
		}
		return nil, fmt.Errorf("download %s: %s", url, resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", url, err)
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("download %s: larger than %d bytes", url, limit)
	}
	return b, nil
}

// Install downloads module name of manifest m for this platform, checks
// its size and sha256, and unpacks it into Dir(home, m.Version),
// replacing what an earlier install there left.
func (in Installer) Install(ctx context.Context, m Manifest, name string) error {
	a, ok := m.Lookup(name, in.Platform)
	if !ok {
		return fmt.Errorf("sax %s has no %s module for %s", m.Version, name, in.Platform)
	}
	if !ValidVersion(m.Version) {
		return fmt.Errorf("bad version %q", m.Version)
	}
	dest := Dir(in.Home, m.Version)
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	fmt.Fprintf(in.progress(), "downloading %s %s (%s)...\n", name, m.Version, humanSize(a.Size))
	archive, err := in.download(ctx, a, dest)
	if err != nil {
		return fmt.Errorf("%s module: %w", name, err)
	}
	defer os.Remove(archive)
	stage, err := os.MkdirTemp(dest, ".unpack-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	if err := unpack(archive, stage); err != nil {
		return fmt.Errorf("%s module: %w", name, err)
	}
	if !isExecutable(filepath.Join(stage, "bin", BinaryName(name))) {
		return fmt.Errorf("%s module: the archive has no bin/%s", name, BinaryName(name))
	}
	if err := merge(stage, dest); err != nil {
		return fmt.Errorf("%s module: %w", name, err)
	}
	fmt.Fprintf(in.progress(), "installed %s %s\n", name, m.Version)
	return nil
}

// download fetches a into a temporary file in dir and checks its size and
// sha256 as it goes; the caller removes the file.
func (in Installer) download(ctx context.Context, a Artifact, dir string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
	if err != nil {
		return "", err
	}
	resp, err := in.client().Do(req)
	if err != nil {
		return "", fmt.Errorf("download: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s: %s", a.URL, resp.Status)
	}
	f, err := os.CreateTemp(dir, ".download-")
	if err != nil {
		return "", err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, a.Size+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n != a.Size {
		err = fmt.Errorf("download %s: got %d bytes, want %d", a.URL, n, a.Size)
	}
	if err == nil {
		if got := hex.EncodeToString(h.Sum(nil)); got != a.SHA256 {
			err = fmt.Errorf("download %s: sha256 %s, want %s", a.URL, got, a.SHA256)
		}
	}
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// unpack extracts a .tar.gz of directories and regular files into dir.
// Anything else (links, devices), and any path that leaves dir, is an
// error.
func unpack(archive, dir string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("unpack: %w", err)
	}
	tr := tar.NewReader(gz)
	var total int64
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("unpack: %w", err)
		}
		rel, err := safeRel(hdr.Name)
		if err != nil {
			return err
		}
		if rel == "" {
			continue
		}
		target := filepath.Join(dir, filepath.FromSlash(rel))
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			total += hdr.Size
			if total > maxUnpacked {
				return fmt.Errorf("unpack: more than %d bytes", int64(maxUnpacked))
			}
			if err := writeFile(target, tr, hdr.FileInfo().Mode().Perm()); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unpack: %s: only files and directories are allowed", hdr.Name)
		}
	}
}

// safeRel is an archive path made relative and clean, "" for the root; an
// absolute path or one with .. is an error.
func safeRel(name string) (string, error) {
	if strings.HasPrefix(name, "/") || strings.Contains(name, `\`) {
		return "", fmt.Errorf("unpack: unsafe path %q", name)
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".." {
			return "", fmt.Errorf("unpack: unsafe path %q", name)
		}
	}
	clean := path.Clean(name)
	if clean == "." {
		return "", nil
	}
	if !filepath.IsLocal(filepath.FromSlash(clean)) {
		return "", fmt.Errorf("unpack: unsafe path %q", name)
	}
	return clean, nil
}

func writeFile(target string, r io.Reader, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm&0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// merge moves every file of src into the same place under dst, replacing
// files there; each replacement is a rename, so a running module keeps
// its old file.
func merge(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if st, err := os.Lstat(target); err == nil && st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symlink: remove it and install again", target)
		}
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		return replaceFile(p, target)
	})
}

// replaceFile renames from over to. Windows can't replace a running
// executable, but can rename it: the old file moves aside first.
func replaceFile(from, to string) error {
	err := os.Rename(from, to)
	if err == nil || !errors.Is(err, os.ErrExist) && !os.IsPermission(err) {
		return err
	}
	old := to + ".old"
	os.Remove(old)
	if rerr := os.Rename(to, old); rerr != nil {
		return err
	}
	return os.Rename(from, to)
}

// Installed is the modules with a binary in Dir(home, version), sorted as
// All.
func Installed(home, version string) []string {
	var names []string
	for _, m := range All {
		if isExecutable(filepath.Join(Dir(home, version), "bin", BinaryName(m.Name))) {
			names = append(names, m.Name)
		}
	}
	return names
}

// Prune removes the module directories of every version but keep. A file
// a running process holds may stay behind (Windows); that's not an error.
func Prune(home, keep string) {
	if !ValidVersion(keep) {
		return
	}
	root := modulesRoot(home)
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() && e.Name() != keep && ValidVersion(e.Name()) {
			os.RemoveAll(filepath.Join(root, e.Name()))
		}
	}
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.0f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// UpdateCore replaces the core executable exe (symlinks resolved) with the
// manifest's core for this platform, after checking its size and sha256.
// A core from the Mac pkg installs the release's pkg instead.
func (in Installer) UpdateCore(ctx context.Context, m Manifest, exe string) error {
	if in.InstallPkg != nil {
		return in.updatePkg(ctx, m.Version)
	}
	a, ok := m.Lookup(CoreName, in.Platform)
	if !ok {
		return fmt.Errorf("sax %s has no core for %s", m.Version, in.Platform)
	}
	real, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return err
	}
	fmt.Fprintf(in.progress(), "downloading sax %s (%s)...\n", m.Version, humanSize(a.Size))
	tmp, err := in.download(ctx, a, filepath.Dir(real))
	if err != nil {
		return fmt.Errorf("sax %s: %w", m.Version, err)
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := updater.ReplaceExecutable(real, tmp); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("replace %s: %w", real, err)
	}
	return nil
}

// Previous is the modules installed for any version, sorted as All: what
// an update carries over.
func Previous(home string) []string {
	root := modulesRoot(home)
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	for _, e := range entries {
		if e.IsDir() && ValidVersion(e.Name()) {
			for _, n := range Installed(home, e.Name()) {
				seen[n] = true
			}
		}
	}
	var names []string
	for _, m := range All {
		if seen[m.Name] {
			names = append(names, m.Name)
		}
	}
	return names
}
