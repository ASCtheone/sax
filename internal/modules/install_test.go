package modules

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type tarEntry struct {
	name string
	body string
	mode int64
	typ  byte
}

func makeTarGz(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		hdr := &tar.Header{Name: e.name, Mode: e.mode, Typeflag: typ, Size: int64(len(e.body))}
		if typ != tar.TypeReg {
			hdr.Size = 0
		}
		if typ == tar.TypeSymlink {
			hdr.Linkname = e.body
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// release serves a signed manifest for version with the given module
// archives at /download/<version>/ and /latest/download/.
type release struct {
	srv      *httptest.Server
	pub      ed25519.PublicKey
	priv     ed25519.PrivateKey
	files    map[string][]byte
	requests []string
}

func newRelease(t *testing.T, version string, archives map[string][]byte) *release {
	t.Helper()
	pub, priv := testKey(t)
	r := &release{pub: pub, files: map[string][]byte{}}
	r.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.requests = append(r.requests, req.URL.Path)
		b, ok := r.files[req.URL.Path]
		if !ok {
			http.NotFound(w, req)
			return
		}
		w.Write(b)
	}))
	t.Cleanup(r.srv.Close)
	m := Manifest{Version: version, Modules: map[string]map[string]Artifact{}}
	platform := Platform(runtime.GOOS, runtime.GOARCH)
	for name, data := range archives {
		file := "sax-" + name + "-" + platform + ".tar.gz"
		if name == CoreName {
			file = "sax-" + platform
		}
		p := "/download/" + version + "/" + file
		r.files[p] = data
		sum := sha256.Sum256(data)
		m.Modules[name] = map[string]Artifact{platform: {URL: r.srv.URL + p, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}}
	}
	// as sax-release does: modules sax 1.22 doesn't know go apart
	extra := Manifest{Version: version, Modules: map[string]map[string]Artifact{}}
	for name, a := range m.Modules {
		if !InBase(name) {
			extra.Modules[name] = a
			delete(m.Modules, name)
		}
	}
	r.priv = priv
	r.publish(t, version, ManifestName, SignatureName, m)
	if len(extra.Modules) > 0 {
		r.publish(t, version, ExtraName, ExtraSignatureName, extra)
	}
	return r
}

// publish signs m and serves it as version's (and latest's) file name.
func (r *release) publish(t *testing.T, version, name, sigName string, m Manifest) {
	t.Helper()
	data, err := m.Encode()
	if err != nil {
		t.Fatal(err)
	}
	sig := Sign(data, r.priv)
	for _, dir := range []string{"/download/" + version + "/", "/latest/download/"} {
		r.files[dir+name] = data
		r.files[dir+sigName] = sig
	}
}

// addVersion publishes an older release on the same server (latest stays).
func (r *release) addVersion(t *testing.T, version string, archives map[string][]byte) {
	t.Helper()
	other := newRelease(t, version, archives)
	for p, b := range other.files {
		if strings.HasPrefix(p, "/download/") {
			r.files[p] = []byte(strings.ReplaceAll(string(b), other.srv.URL, r.srv.URL))
		}
	}
	// re-sign its manifest with this server's key and URLs
	data := r.files["/download/"+version+"/"+ManifestName]
	r.files["/download/"+version+"/"+SignatureName] = Sign(data, r.priv)
}

func (r *release) installer(home string) Installer {
	return Installer{
		Home:     home,
		Platform: Platform(runtime.GOOS, runtime.GOARCH),
		Keys:     []ed25519.PublicKey{r.pub},
		Base:     r.srv.URL,
		Client:   r.srv.Client(),
	}
}

func cmArchive(t *testing.T) []byte {
	return makeTarGz(t, []tarEntry{
		{name: "bin/", typ: tar.TypeDir, mode: 0o755},
		{name: "bin/" + BinaryName("cm"), body: "#!/bin/sh\necho v1.5.0\n", mode: 0o755},
		{name: "libexec/sax/sax-machine", body: "machine", mode: 0o755},
		{name: "share/sax/machine/initrd.gz", body: "initrd", mode: 0o644},
	})
}

func TestInstall(t *testing.T) {
	home := t.TempDir()
	r := newRelease(t, "v1.5.0", map[string][]byte{"cm": cmArchive(t)})
	in := r.installer(home)
	var progress bytes.Buffer
	in.Progress = &progress

	m, err := in.FetchManifest(context.Background(), "latest")
	if err != nil {
		t.Fatal(err)
	}
	if err := in.Install(context.Background(), m, "cm"); err != nil {
		t.Fatal(err)
	}
	dir := Dir(home, "v1.5.0")
	for _, f := range []string{"bin/" + BinaryName("cm"), "libexec/sax/sax-machine", "share/sax/machine/initrd.gz"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("missing %s: %v", f, err)
		}
	}
	if got := Installed(home, "v1.5.0"); strings.Join(got, ",") != "cm" {
		t.Errorf("Installed = %v", got)
	}
	if !strings.Contains(progress.String(), "installed cm v1.5.0") {
		t.Errorf("progress = %q", progress.String())
	}
	left, _ := filepath.Glob(filepath.Join(dir, ".*"))
	if len(left) != 0 {
		t.Errorf("leftovers: %v", left)
	}

	// again: an update in place
	if err := in.Install(context.Background(), m, "cm"); err != nil {
		t.Fatalf("reinstall: %v", err)
	}
}

func TestFetchManifestVersioned(t *testing.T) {
	r := newRelease(t, "v1.5.0", map[string][]byte{"cm": cmArchive(t)})
	in := r.installer(t.TempDir())
	if _, err := in.FetchManifest(context.Background(), "v1.5.0"); err != nil {
		t.Fatal(err)
	}
	// a release whose manifest claims another version
	r.files["/download/v1.4.0/"+ManifestName] = r.files["/download/v1.5.0/"+ManifestName]
	r.files["/download/v1.4.0/"+SignatureName] = r.files["/download/v1.5.0/"+SignatureName]
	if _, err := in.FetchManifest(context.Background(), "v1.4.0"); err == nil || !strings.Contains(err.Error(), "says version v1.5.0") {
		t.Errorf("mismatched version: %v", err)
	}
	if _, err := in.FetchManifest(context.Background(), "v9.9.9"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("missing release: %v", err)
	}
}

func TestFetchManifestUntrusted(t *testing.T) {
	r := newRelease(t, "v1.5.0", map[string][]byte{"cm": cmArchive(t)})
	in := r.installer(t.TempDir())
	other, _ := testKey(t)
	in.Keys = []ed25519.PublicKey{other}
	if _, err := in.FetchManifest(context.Background(), "latest"); err == nil {
		t.Error("an untrusted manifest verifies")
	}
}

func TestInstallRejectsBadDownloads(t *testing.T) {
	good := cmArchive(t)
	tests := map[string]func(r *release){
		"tampered": func(r *release) {
			p := "/download/v1.5.0/sax-cm-" + Platform(runtime.GOOS, runtime.GOARCH) + ".tar.gz"
			b := append([]byte(nil), r.files[p]...)
			b[len(b)-1] ^= 0xff
			r.files[p] = b
		},
		"truncated": func(r *release) {
			p := "/download/v1.5.0/sax-cm-" + Platform(runtime.GOOS, runtime.GOARCH) + ".tar.gz"
			r.files[p] = r.files[p][:10]
		},
		"longer": func(r *release) {
			p := "/download/v1.5.0/sax-cm-" + Platform(runtime.GOOS, runtime.GOARCH) + ".tar.gz"
			r.files[p] = append(append([]byte(nil), r.files[p]...), 'x')
		},
		"gone": func(r *release) {
			delete(r.files, "/download/v1.5.0/sax-cm-"+Platform(runtime.GOOS, runtime.GOARCH)+".tar.gz")
		},
	}
	for name, breakIt := range tests {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			r := newRelease(t, "v1.5.0", map[string][]byte{"cm": good})
			in := r.installer(home)
			m, err := in.FetchManifest(context.Background(), "latest")
			if err != nil {
				t.Fatal(err)
			}
			breakIt(r)
			if err := in.Install(context.Background(), m, "cm"); err == nil {
				t.Fatal("installed a bad download")
			}
			if got := Installed(home, "v1.5.0"); len(got) != 0 {
				t.Errorf("Installed = %v after a failed install", got)
			}
			left, _ := filepath.Glob(filepath.Join(Dir(home, "v1.5.0"), ".*"))
			if len(left) != 0 {
				t.Errorf("leftovers: %v", left)
			}
		})
	}
}

func TestInstallRejectsBadArchives(t *testing.T) {
	bin := "bin/" + BinaryName("cm")
	tests := map[string][]tarEntry{
		"escape":   {{name: "../evil", body: "x", mode: 0o644}, {name: bin, body: "x", mode: 0o755}},
		"absolute": {{name: "/etc/evil", body: "x", mode: 0o644}},
		"symlink":  {{name: bin, typ: tar.TypeSymlink, body: "/bin/sh"}},
		"no bin":   {{name: "libexec/sax/sax-machine", body: "x", mode: 0o755}},
		"not exec": {{name: bin, body: "x", mode: 0o644}},
	}
	if runtime.GOOS == "windows" {
		delete(tests, "not exec")
	}
	for name, entries := range tests {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			r := newRelease(t, "v1.5.0", map[string][]byte{"cm": makeTarGz(t, entries)})
			in := r.installer(home)
			m, err := in.FetchManifest(context.Background(), "latest")
			if err != nil {
				t.Fatal(err)
			}
			if err := in.Install(context.Background(), m, "cm"); err == nil {
				t.Fatal("installed a bad archive")
			}
			if _, err := os.Stat(filepath.Join(home, ".sax", "modules", "evil")); err == nil {
				t.Error("an archive wrote outside the module directory")
			}
		})
	}
}

func TestInstallNoPlatform(t *testing.T) {
	r := newRelease(t, "v1.5.0", map[string][]byte{"cm": cmArchive(t)})
	in := r.installer(t.TempDir())
	m, err := in.FetchManifest(context.Background(), "latest")
	if err != nil {
		t.Fatal(err)
	}
	in.Platform = "plan9-mips"
	if err := in.Install(context.Background(), m, "cm"); err == nil || !strings.Contains(err.Error(), "no cm module for plan9-mips") {
		t.Errorf("err = %v", err)
	}
	if err := in.Install(context.Background(), m, "vm"); err == nil {
		t.Error("installed a module the manifest lacks")
	}
}

func TestPrune(t *testing.T) {
	home := t.TempDir()
	for _, v := range []string{"v1.0.0", "v1.1.0", "v1.2.0"} {
		writeBin(t, filepath.Join(Dir(home, v), "bin"), BinaryName("cm"))
	}
	if err := os.MkdirAll(filepath.Join(Dir(home, "v1.2.0"), "..", ".unpack-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	Prune(home, "v1.2.0")
	entries, _ := os.ReadDir(filepath.Dir(Dir(home, "v1.2.0")))
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if strings.Join(names, ",") != ".unpack-1,v1.2.0" {
		t.Errorf("after Prune: %v", names)
	}
	Prune(filepath.Join(home, "nothing"), "v1") // no modules dir: no panic
}

func TestSafeRel(t *testing.T) {
	good := map[string]string{"bin/sax-cm": "bin/sax-cm", "./bin/": "bin", ".": "", "a//b": "a/b"}
	for in, want := range good {
		if got, err := safeRel(in); err != nil || got != want {
			t.Errorf("safeRel(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"../x", "a/../../x", "/abs", `a\b`, "a/.."} {
		if _, err := safeRel(bad); err == nil {
			t.Errorf("safeRel(%q) accepted", bad)
		}
	}
}

func TestHumanSize(t *testing.T) {
	for n, want := range map[int64]string{12: "12 B", 4096: "4 KB", 45 << 20: "45 MB"} {
		if got := humanSize(n); got != want {
			t.Errorf("humanSize(%d) = %q, want %q", n, got, want)
		}
	}
}

func kArchive(t *testing.T) []byte {
	return makeTarGz(t, []tarEntry{{name: "bin/" + BinaryName("k"), body: "#!/bin/sh\necho v1.5.0\n", mode: 0o755}})
}

// Modules sax 1.22 doesn't know come from extra-modules.json, so that
// modules.json stays readable to it.
func TestFetchManifestExtra(t *testing.T) {
	r := newRelease(t, "v1.5.0", map[string][]byte{"cm": cmArchive(t), "k": kArchive(t)})
	if strings.Contains(string(r.files["/latest/download/"+ManifestName]), `"k"`) {
		t.Fatal("modules.json lists k")
	}
	in := r.installer(t.TempDir())
	for _, v := range []string{"latest", "v1.5.0"} {
		m, err := in.FetchManifest(context.Background(), v)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(m.Names(), ",") != "cm,k" {
			t.Fatalf("%s: names %v", v, m.Names())
		}
	}
	m, _ := in.FetchManifest(context.Background(), "latest")
	if err := in.Install(context.Background(), m, "k"); err != nil {
		t.Fatal(err)
	}
	// a latest extra list of another release (mid-publish) is left out
	other := Manifest{Version: "v1.6.0", Modules: map[string]map[string]Artifact{"k": m.Modules["k"]}}
	r.publish(t, "v1.6.0", ExtraName, ExtraSignatureName, other)
	if m, err := in.FetchManifest(context.Background(), "latest"); err != nil || strings.Join(m.Names(), ",") != "cm" {
		t.Fatalf("mismatched extra: %v %v", m.Names(), err)
	}
	// a pinned release's must match
	r.files["/download/v1.5.0/"+ExtraName] = r.files["/download/v1.6.0/"+ExtraName]
	r.files["/download/v1.5.0/"+ExtraSignatureName] = r.files["/download/v1.6.0/"+ExtraSignatureName]
	if _, err := in.FetchManifest(context.Background(), "v1.5.0"); err == nil || !strings.Contains(err.Error(), "says version v1.6.0") {
		t.Fatalf("pinned mismatched extra: %v", err)
	}
	// a bad signature is an error, not a missing list
	r.files["/download/v1.5.0/"+ExtraSignatureName] = []byte("bad")
	if _, err := in.FetchManifest(context.Background(), "v1.5.0"); err == nil {
		t.Fatal("bad extra signature accepted")
	}
	// none at all (sax 1.22's releases): the base list
	delete(r.files, "/download/v1.5.0/"+ExtraName)
	if m, err := in.FetchManifest(context.Background(), "v1.5.0"); err != nil || strings.Join(m.Names(), ",") != "cm" {
		t.Fatalf("no extra: %v %v", m.Names(), err)
	}
}
