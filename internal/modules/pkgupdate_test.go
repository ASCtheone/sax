package modules

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// addPackages publishes version's packages.json with a Mac pkg of data for
// this platform.
func (r *release) addPackages(t *testing.T, version string, data []byte) {
	t.Helper()
	platform := Platform(runtime.GOOS, runtime.GOARCH)
	p := "/download/" + version + "/sax-" + strings.TrimPrefix(version, "v") + "-" + platform + ".pkg"
	r.files[p] = data
	sum := sha256.Sum256(data)
	m := Manifest{Version: version, Modules: map[string]map[string]Artifact{
		PkgName: {platform: {URL: r.srv.URL + p, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}},
	}}
	b, err := m.Encode()
	if err != nil {
		t.Fatal(err)
	}
	r.files["/download/"+version+"/"+PackagesName] = b
	r.files["/download/"+version+"/"+PackagesSignatureName] = Sign(b, r.priv)
}

// pkgEnv is a core of version installed from the Mac pkg; installs
// records what InstallPkg was given, and what the file held.
func pkgEnv(t *testing.T, r *release, version string, fail error) (Env, *[]string, *[][]string) {
	t.Helper()
	env, reexecs := installEnv(t, r, version)
	var installs []string
	env.Installer.InstallPkg = func(_ context.Context, pkg, _ string) error {
		b, err := os.ReadFile(pkg)
		if err != nil {
			return err
		}
		installs = append(installs, filepath.Base(pkg)+"="+string(b))
		return fail
	}
	return env, &installs, reexecs
}

func TestUpdatePkgCore(t *testing.T) {
	r := newRelease(t, "v1.17.0", map[string][]byte{CoreName: []byte("bare core"), "term": moduleArchive(t, "term", "v1.17.0")})
	r.addPackages(t, "v1.17.0", []byte("the pkg"))
	env, installs, reexecs := pkgEnv(t, r, "v1.16.0", nil)
	writeBin(t, filepath.Join(Dir(env.Installer.Home, "v1.16.0"), "bin"), BinaryName("term"))
	before, _ := os.ReadFile(env.Exe)

	var out bytes.Buffer
	updated, err := Update(context.Background(), env, &out)
	if err != nil || !updated {
		t.Fatalf("Update = %v, %v", updated, err)
	}
	if len(*installs) != 1 || (*installs)[0] != "sax-v1.17.0.pkg=the pkg" {
		t.Errorf("installs = %v", *installs)
	}
	if after, _ := os.ReadFile(env.Exe); !bytes.Equal(before, after) {
		t.Error("the pkg's sax was replaced by hand: the installer does that")
	}
	if !strings.Contains(out.String(), "updated sax v1.16.0 -> v1.17.0") {
		t.Errorf("out = %q", out.String())
	}
	if len(*reexecs) != 1 || strings.Join((*reexecs)[0], " ") != PluginCommand+" -i term" {
		t.Errorf("reexecs = %v", *reexecs)
	}
}

func TestInstallCommandUpdatesPkgCore(t *testing.T) {
	r := newRelease(t, "v1.17.0", map[string][]byte{"cm": moduleArchive(t, "cm", "v1.17.0")})
	r.addPackages(t, "v1.17.0", []byte("the pkg"))
	env, installs, reexecs := pkgEnv(t, r, "v1.16.0", nil)
	if code, _, errOut := runPlugin(t, env, "-i", "cm"); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if len(*installs) != 1 || len(*reexecs) != 1 {
		t.Errorf("installs %v, reexecs %v", *installs, *reexecs)
	}
}

func TestInstallCommandPkgCoreFallsBack(t *testing.T) {
	r := newRelease(t, "v1.17.0", map[string][]byte{"cm": moduleArchive(t, "cm", "v1.17.0")})
	r.addVersion(t, "v1.16.0", map[string][]byte{"cm": moduleArchive(t, "cm", "v1.16.0")})
	r.addPackages(t, "v1.17.0", []byte("the pkg"))
	env, installs, reexecs := pkgEnv(t, r, "v1.16.0", errors.New("no terminal"))
	code, out, errOut := runPlugin(t, env, "-i", "cm")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if len(*installs) != 1 || len(*reexecs) != 0 {
		t.Errorf("installs %v, reexecs %v", *installs, *reexecs)
	}
	if !strings.Contains(out, "didn't update: no terminal") || !strings.Contains(out, "installed cm v1.16.0") {
		t.Errorf("out = %q", out)
	}
	if got := Installed(env.Installer.Home, "v1.16.0"); strings.Join(got, ",") != "cm" {
		t.Errorf("Installed = %v", got)
	}
}

func TestUpdatePkgRefusals(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(r *release)
		fail  error
		want  string
	}{
		{"no packages.json", func(r *release) {}, nil, "Mac package"},
		{"tampered pkg", func(r *release) {
			r.files["/download/v1.17.0/sax-1.17.0-"+Platform(runtime.GOOS, runtime.GOARCH)+".pkg"] = []byte("bad pkg")
		}, nil, "sha256"},
		{"bad signature", func(r *release) {
			r.files["/download/v1.17.0/"+PackagesSignatureName] = r.files["/download/v1.17.0/"+SignatureName]
		}, nil, "signature"},
		{"installer fails", func(r *release) {}, errors.New("sudo installer: exit 1"), "sudo installer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRelease(t, "v1.17.0", map[string][]byte{CoreName: []byte("bare core")})
			if tc.name != "no packages.json" {
				r.addPackages(t, "v1.17.0", []byte("the pkg"))
			}
			tc.setup(r)
			env, installs, reexecs := pkgEnv(t, r, "v1.16.0", tc.fail)
			var out bytes.Buffer
			_, err := Update(context.Background(), env, &out)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
			if tc.fail == nil && len(*installs) != 0 {
				t.Errorf("installed %v", *installs)
			}
			if len(*reexecs) != 0 {
				t.Errorf("reexec after a failed update: %v", *reexecs)
			}
		})
	}
}

func TestUpdatePkgCleansUp(t *testing.T) {
	r := newRelease(t, "v1.17.0", map[string][]byte{CoreName: []byte("bare core")})
	r.addPackages(t, "v1.17.0", []byte("the pkg"))
	env, _, _ := pkgEnv(t, r, "v1.16.0", nil)
	var seen string
	env.Installer.InstallPkg = func(_ context.Context, pkg, sum string) error {
		if want := sha256.Sum256([]byte("the pkg")); sum != hex.EncodeToString(want[:]) {
			t.Errorf("sum %s", sum)
		}
		seen = pkg
		return nil
	}
	if _, err := Update(context.Background(), env, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(seen)); !os.IsNotExist(err) {
		t.Errorf("left %s behind", filepath.Dir(seen))
	}
}
