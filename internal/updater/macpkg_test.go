package updater

import (
	"context"
	"errors"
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
	installErr        error
	calls             []string
}

func (f *fakeMac) run(_ context.Context, name string, args ...string) (string, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	switch name {
	case "codesign":
		return f.codesign, f.codesignErr
	case "pkgutil":
		return f.pkgutil, f.pkgutilErr
	case "sudo":
		return "", f.installErr
	}
	return "", errors.New("unexpected " + name)
}

func TestPkgInstallerInstalls(t *testing.T) {
	f := &fakeMac{codesign: signedExe, pkgutil: signedPkg}
	p := PkgInstaller{Exe: "/usr/local/sax/bin/sax", Run: f.run, Interactive: func() bool { return true }}
	if err := p.Install(context.Background(), "/tmp/x/sax.pkg"); err != nil {
		t.Fatal(err)
	}
	want := "sudo installer -pkg /tmp/x/sax.pkg -target /"
	if last := f.calls[len(f.calls)-1]; last != want {
		t.Errorf("ran %q, want %q", last, want)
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
		{"ad-hoc sax", fakeMac{codesign: "Signature=adhoc\nTeamIdentifier=not set\n", pkgutil: signedPkg}, "isn't signed by a Developer ID team"},
		{"unsigned sax", fakeMac{codesignErr: errors.New("exit 1")}, "exit 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := tc.f
			p := PkgInstaller{Exe: "/usr/local/sax/bin/sax", Run: f.run, Interactive: func() bool { return true }}
			err := p.Install(context.Background(), "/tmp/x/sax.pkg")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
			for _, c := range f.calls {
				if strings.HasPrefix(c, "sudo") {
					t.Errorf("installed anyway: %s", c)
				}
			}
		})
	}
}

func TestPkgInstallerNoTerminal(t *testing.T) {
	f := &fakeMac{codesign: signedExe, pkgutil: signedPkg}
	p := PkgInstaller{Exe: "/usr/local/sax/bin/sax", Run: f.run, Interactive: func() bool { return false }}
	if err := p.Install(context.Background(), "/tmp/x/sax.pkg"); !errors.Is(err, errNoTerminal) {
		t.Errorf("err = %v", err)
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "sudo") {
			t.Errorf("ran %s", c)
		}
	}
}

func TestPkgInstallerInstallFails(t *testing.T) {
	f := &fakeMac{codesign: signedExe, pkgutil: signedPkg, installErr: errors.New("exit 1")}
	p := PkgInstaller{Exe: "/usr/local/sax/bin/sax", Run: f.run, Interactive: func() bool { return true }}
	if err := p.Install(context.Background(), "/tmp/x/sax.pkg"); err == nil || !strings.Contains(err.Error(), "sudo installer") {
		t.Errorf("err = %v", err)
	}
}
