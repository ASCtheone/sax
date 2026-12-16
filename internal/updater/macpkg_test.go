package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testTeam = "TEAMID0001"

// pkgutil --check-signature of a release pkg (the signer's name left out).
const signedPkg = `Package "sax-1.17.0-darwin-arm64.pkg":
   Status: signed by a developer certificate issued by Apple for distribution
   Notarization: trusted by the Apple notary service
   Signed with a trusted timestamp on: 2026-12-16 01:52:10 +0000
   Certificate Chain:
    1. Developer ID Installer: NAME (TEAMID0001)
       Expires: 2028-01-14 03:58:53 +0000
       ------------------------------------------------------------------------
    2. Developer ID Certification Authority
       ------------------------------------------------------------------------
    3. Apple Root CA
`

// codesign -dv --verbose=2 of a release sax.
const signedExe = `Executable=/usr/local/sax/bin/sax
Format=Mach-O thin (arm64)
Authority=Developer ID Application: NAME
Authority=Developer ID Certification Authority
Authority=Apple Root CA
TeamIdentifier=TEAMID0001
`

type fakeMac struct {
	codesign, pkgutil string
	codesignErr       error
	pkgutilErr        error
	stageErr          error
	installErr        error
	tamper            bool // the staged copy differs from the download
	calls             []string
	installed         bool
	removed           string
}

func (f *fakeMac) run(_ context.Context, name string, args ...string) (string, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	switch name {
	case codesignBin:
		return f.codesign, f.codesignErr
	case pkgutilBin:
		return f.pkgutil, f.pkgutilErr
	case sudoBin:
		switch args[0] {
		case shBin: // stageScript: sh -c SCRIPT sh PKG ROOT
			if f.stageErr != nil {
				return "", f.stageErr
			}
			dir := filepath.Join(args[5], "sax-pkg.test")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return "", err
			}
			b, err := os.ReadFile(args[4])
			if err != nil {
				return "", err
			}
			if f.tamper {
				b = append(b, '!')
			}
			return filepath.Join(dir, "sax.pkg") + "\n", os.WriteFile(filepath.Join(dir, "sax.pkg"), b, 0o644)
		case rmBin:
			f.removed = args[2]
			return "", nil
		case installerBin:
			f.installed = f.installErr == nil
			return "", f.installErr
		}
	}
	return "", errors.New("unexpected " + name)
}

// newPkg is a downloaded pkg and its sha256; stageRoot moves to a temp dir.
func newPkg(t *testing.T) (string, string) {
	t.Helper()
	old := stageRoot
	stageRoot = t.TempDir()
	t.Cleanup(func() { stageRoot = old })
	pkg := filepath.Join(t.TempDir(), "sax-v1.17.0.pkg")
	if err := os.WriteFile(pkg, []byte("the pkg"), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("the pkg"))
	return pkg, hex.EncodeToString(sum[:])
}

func installer(f *fakeMac, tty bool) PkgInstaller {
	return PkgInstaller{Exe: "/usr/local/sax/bin/sax", Run: f.run, Interactive: func() bool { return tty }}
}

func TestPkgInstallerInstalls(t *testing.T) {
	pkg, sum := newPkg(t)
	f := &fakeMac{codesign: signedExe, pkgutil: signedPkg}
	if err := installer(f, true).Install(context.Background(), pkg, sum); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(stageRoot, "sax-pkg.test", "sax.pkg")
	want := []string{
		codesignBin + " --verify --strict /usr/local/sax/bin/sax",
		pkgutilBin + " --check-signature " + staged,
		sudoBin + " " + installerBin + " -pkg " + staged + " -target /",
	}
	all := strings.Join(f.calls, "\n")
	for _, w := range want {
		if !strings.Contains(all, w) {
			t.Errorf("didn't run %q in\n%s", w, all)
		}
	}
	if !f.installed || f.removed != filepath.Dir(staged) {
		t.Errorf("installed %v, removed %q", f.installed, f.removed)
	}
}

func TestPkgInstallerRefuses(t *testing.T) {
	other := strings.Replace(signedPkg, "(TEAMID0001)", "(OTHERTEAM1)", 1)
	for _, tc := range []struct {
		name string
		f    fakeMac
		want string
	}{
		{"another team", fakeMac{codesign: signedExe, pkgutil: other}, "team OTHERTEAM1"},
		{"not notarized", fakeMac{codesign: signedExe, pkgutil: strings.Replace(signedPkg, pkgNotarized, "", 1)}, "isn't notarized"},
		{"not for distribution", fakeMac{codesign: signedExe, pkgutil: strings.Replace(signedPkg, pkgStatusOK, "Status: signed by untrusted certificate", 1)}, "Status: signed by untrusted"},
		{"no installer cert", fakeMac{codesign: signedExe, pkgutil: strings.Replace(signedPkg, "Developer ID Installer", "Apple Development", 1)}, "Developer ID Installer"},
		{"unsigned pkg", fakeMac{codesign: signedExe, pkgutil: "Package \"x.pkg\":\n   Status: no signature\n", pkgutilErr: errors.New("exit 1")}, "Status: no signature"},
		{"not a pkg", fakeMac{codesign: signedExe, pkgutil: "Could not open package\n", pkgutilErr: errors.New("exit 1")}, "Could not open package"},
		{"ad-hoc sax", fakeMac{codesign: "Signature=adhoc\nTeamIdentifier=not set\n", pkgutil: signedPkg}, "isn't signed by a Developer ID team"},
		{"unsigned sax", fakeMac{codesignErr: errors.New("exit 1")}, "doesn't verify"},
		{"changed after download", fakeMac{codesign: signedExe, pkgutil: signedPkg, tamper: true}, "changed after download"},
		{"copy cancelled", fakeMac{codesign: signedExe, pkgutil: signedPkg, stageErr: errors.New("exit 1")}, "copy the new pkg"},
		{"installer fails", fakeMac{codesign: signedExe, pkgutil: signedPkg, installErr: errors.New("exit 1")}, "sudo installer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pkg, sum := newPkg(t)
			f := tc.f
			err := installer(&f, true).Install(context.Background(), pkg, sum)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
			if f.installed {
				t.Error("installed anyway")
			}
		})
	}
}

func TestPkgInstallerBadStagePath(t *testing.T) {
	pkg, sum := newPkg(t)
	f := &fakeMac{codesign: signedExe, pkgutil: signedPkg}
	run := func(ctx context.Context, name string, args ...string) (string, error) {
		if name == sudoBin && args[0] == shBin {
			return "/etc/sax.pkg\n", nil
		}
		return f.run(ctx, name, args...)
	}
	p := PkgInstaller{Exe: "/usr/local/sax/bin/sax", Run: run, Interactive: func() bool { return true }}
	if err := p.Install(context.Background(), pkg, sum); err == nil || !strings.Contains(err.Error(), "unexpected path") {
		t.Errorf("err = %v", err)
	}
	if f.installed || f.removed != "" {
		t.Errorf("installed %v, removed %q", f.installed, f.removed)
	}
}

func TestPkgInstallerNoTerminal(t *testing.T) {
	pkg, sum := newPkg(t)
	f := &fakeMac{codesign: signedExe, pkgutil: signedPkg}
	if err := installer(f, false).Install(context.Background(), pkg, sum); !errors.Is(err, ErrNoTerminal) {
		t.Errorf("err = %v", err)
	}
	if len(f.calls) != 0 {
		t.Errorf("ran %v", f.calls)
	}
}

func TestPkgInstallerVerify(t *testing.T) {
	f := &fakeMac{codesign: signedExe, pkgutil: signedPkg}
	if err := installer(f, false).Verify(context.Background(), "/x.pkg"); err != nil {
		t.Error(err)
	}
}
