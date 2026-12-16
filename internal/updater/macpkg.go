package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// A Mac pkg install updates itself by installing the release's new pkg
// with the macOS installer (sudo asks for the password): that keeps the
// install's receipt right and its files owned by root. The pkg must be
// signed by the same Developer ID team as the running sax and notarized.

// The tools, by path: a directory early on the user's PATH mustn't stand
// in for them.
const (
	sudoBin      = "/usr/bin/sudo"
	installerBin = "/usr/sbin/installer"
	pkgutilBin   = "/usr/sbin/pkgutil"
	codesignBin  = "/usr/bin/codesign"
	shBin        = "/bin/sh"
	rmBin        = "/bin/rm"
)

// stageScript (as root) copies the pkg $1 into a new directory under $2
// that only root can write, and prints the copy's path: checked there, the
// pkg can't change before the installer reads it.
const stageScript = `set -e
d=$(/usr/bin/mktemp -d "$2/sax-pkg.XXXXXX")
/bin/chmod 755 "$d"
/bin/cp "$1" "$d/sax.pkg" || { /bin/rm -rf "$d"; exit 1; }
/bin/chmod 644 "$d/sax.pkg"
echo "$d/sax.pkg"`

// stageRoot is where stageScript makes its directory.
var stageRoot = "/private/tmp"

// PkgRunner runs a command and returns its output; tests stub it.
type PkgRunner func(ctx context.Context, name string, args ...string) (string, error)

// PkgInstaller installs a downloaded Mac pkg over this sax.
type PkgInstaller struct {
	Exe string    // the running sax, whose signing team the pkg must share
	Run PkgRunner // nil: exec
	// Interactive: sudo may ask for the password, which needs a terminal.
	// nil: one is there if /dev/tty opens.
	Interactive func() bool
}

var (
	teamIDRe     = regexp.MustCompile(`(?m)^TeamIdentifier=([A-Z0-9]{10})\s*$`)
	pkgSignerRe  = regexp.MustCompile(`(?m)^\s*1\. Developer ID Installer: .*\(([A-Z0-9]{10})\)\s*$`)
	pkgStatusOK  = "Status: signed by a developer certificate issued by Apple for distribution"
	pkgNotarized = "Notarization: trusted by the Apple notary service"
)

// ErrNoTerminal is an update that needs the password but has no terminal
// to ask in.
var ErrNoTerminal = errors.New("updating the Mac package needs your password: run sax update in a terminal")

func (p PkgInstaller) run(ctx context.Context, name string, args ...string) (string, error) {
	if p.Run != nil {
		return p.Run(ctx, name, args...)
	}
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return string(out), err
}

// sudo runs args as root on the terminal, and returns what it printed when
// capture is set. Ctrl-C reaches sudo from the terminal: a cancelled
// context mustn't kill sudo and leave its installer running.
func (p PkgInstaller) sudo(ctx context.Context, capture bool, args ...string) (string, error) {
	if p.Run != nil {
		return p.Run(ctx, sudoBin, args...)
	}
	cmd := exec.Command(sudoBin, args...)
	cmd.Stdin, cmd.Stderr = os.Stdin, os.Stderr
	if capture {
		out, err := cmd.Output()
		return string(out), err
	}
	cmd.Stdout = os.Stdout
	return "", cmd.Run()
}

func (p PkgInstaller) interactive() bool {
	if p.Interactive != nil {
		return p.Interactive()
	}
	tty, err := os.Open("/dev/tty")
	if err != nil {
		return false
	}
	tty.Close()
	return true
}

// Install copies pkg where only root can write, checks the copy's sha256
// (hex) and that it is notarized and signed by this sax's Developer ID
// team, and installs it with sudo installer.
func (p PkgInstaller) Install(ctx context.Context, pkg, sha string) error {
	if !p.interactive() {
		return ErrNoTerminal
	}
	team, err := p.exeTeam(ctx)
	if err != nil {
		return err
	}
	out, err := p.sudo(ctx, true, shBin, "-c", stageScript, "sh", pkg, stageRoot)
	if err != nil {
		return fmt.Errorf("copy the new pkg: %w", err)
	}
	staged := strings.TrimSpace(out)
	dir := filepath.Dir(staged)
	if filepath.Base(staged) != "sax.pkg" || filepath.Dir(dir) != stageRoot || !strings.HasPrefix(filepath.Base(dir), "sax-pkg.") {
		return fmt.Errorf("copy the new pkg: unexpected path %q", staged)
	}
	defer p.sudo(context.Background(), true, rmBin, "-rf", dir)
	if err := checkSHA256(staged, sha); err != nil {
		return err
	}
	if err := p.verifyPkg(ctx, staged, team); err != nil {
		return err
	}
	if _, err := p.sudo(ctx, false, installerBin, "-pkg", staged, "-target", "/"); err != nil {
		return fmt.Errorf("sudo installer: %w", err)
	}
	return nil
}

// checkSHA256 checks file's sha256 is want (hex).
func checkSHA256(file, want string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("the new pkg changed after download: sha256 %s, want %s", got, want)
	}
	return nil
}

// Verify checks pkg is signed for distribution by the running sax's
// Developer ID team and notarized.
func (p PkgInstaller) Verify(ctx context.Context, pkg string) error {
	team, err := p.exeTeam(ctx)
	if err != nil {
		return err
	}
	return p.verifyPkg(ctx, pkg, team)
}

func (p PkgInstaller) verifyPkg(ctx context.Context, pkg, team string) error {
	out, err := p.run(ctx, pkgutilBin, "--check-signature", pkg)
	if err != nil {
		if strings.Contains(out, "Status:") {
			return fmt.Errorf("the new pkg isn't signed: %s", statusLine(out))
		}
		return fmt.Errorf("check the new pkg's signature: %s", firstLine(out, err))
	}
	signer, err := pkgSigner(out)
	if err != nil {
		return err
	}
	if signer != team {
		return fmt.Errorf("the new pkg is signed by team %s, this sax by %s", signer, team)
	}
	return nil
}

// exeTeam is the Developer ID team that signed the running sax.
func (p PkgInstaller) exeTeam(ctx context.Context) (string, error) {
	if out, err := p.run(ctx, codesignBin, "--verify", "--strict", p.Exe); err != nil {
		return "", fmt.Errorf("this sax's signature doesn't verify: %s", firstLine(out, err))
	}
	out, err := p.run(ctx, codesignBin, "-dv", "--verbose=2", p.Exe)
	if err != nil {
		return "", fmt.Errorf("this sax's signature: %s", firstLine(out, err))
	}
	m := teamIDRe.FindStringSubmatch(out)
	if m == nil {
		return "", errors.New("this sax isn't signed by a Developer ID team, so it can't check a new pkg")
	}
	return m[1], nil
}

// pkgSigner is the team of pkgutil --check-signature's output, if the pkg
// is signed for distribution and notarized.
func pkgSigner(out string) (string, error) {
	if !strings.Contains(out, pkgStatusOK) {
		return "", fmt.Errorf("the new pkg isn't signed for distribution: %s", statusLine(out))
	}
	if !strings.Contains(out, pkgNotarized) {
		return "", errors.New("the new pkg isn't notarized")
	}
	m := pkgSignerRe.FindStringSubmatch(out)
	if m == nil {
		return "", errors.New("the new pkg isn't signed with a Developer ID Installer certificate")
	}
	return m[1], nil
}

func statusLine(out string) string {
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); strings.HasPrefix(l, "Status:") {
			return l
		}
	}
	return "no status"
}

func firstLine(out string, err error) string {
	if l, _, _ := strings.Cut(strings.TrimSpace(out), "\n"); l != "" {
		return l
	}
	return err.Error()
}
