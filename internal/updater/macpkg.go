package updater

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
)

// A Mac pkg install updates itself by installing the release's new pkg
// with the macOS installer (sudo asks for the password): that keeps the
// install's receipt right and its files owned by root. The pkg must be
// signed by the same Developer ID team as the running sax and notarized.

// PkgRunner runs a command and returns its combined output; tests stub
// it.
type PkgRunner func(ctx context.Context, name string, args ...string) (string, error)

// PkgInstaller installs a downloaded Mac pkg over this sax.
type PkgInstaller struct {
	Exe string    // the running sax, whose signing team the pkg must share
	Run PkgRunner // nil: exec
	// Interactive runs the installer with sudo, which may ask for the
	// password: it needs a terminal. nil: one is there if /dev/tty opens.
	Interactive func() bool
}

var (
	teamIDRe     = regexp.MustCompile(`(?m)^TeamIdentifier=([A-Z0-9]{10})\s*$`)
	pkgSignerRe  = regexp.MustCompile(`(?m)^\s*1\. Developer ID Installer: .*\(([A-Z0-9]{10})\)\s*$`)
	pkgStatusOK  = "Status: signed by a developer certificate issued by Apple for distribution"
	pkgNotarized = "Notarization: trusted by the Apple notary service"
)

// errNoTerminal is an update that needs the password but has no terminal
// to ask in.
var errNoTerminal = errors.New("updating the Mac package needs your password: run sax update in a terminal")

func (p PkgInstaller) run(ctx context.Context, name string, args ...string) (string, error) {
	if p.Run != nil {
		return p.Run(ctx, name, args...)
	}
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return string(out), err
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

// Install checks pkg and installs it with sudo installer.
func (p PkgInstaller) Install(ctx context.Context, pkg string) error {
	if err := p.Verify(ctx, pkg); err != nil {
		return err
	}
	if !p.interactive() {
		return errNoTerminal
	}
	args := []string{"installer", "-pkg", pkg, "-target", "/"}
	var err error
	if p.Run != nil {
		_, err = p.Run(ctx, "sudo", args...)
	} else {
		// sudo asks for the password on the terminal, installer reports
		// there
		cmd := exec.CommandContext(ctx, "sudo", args...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		err = cmd.Run()
	}
	if err != nil {
		return fmt.Errorf("sudo installer: %w", err)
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
	out, err := p.run(ctx, "pkgutil", "--check-signature", pkg)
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
	out, err := p.run(ctx, "codesign", "-dv", "--verbose=2", p.Exe)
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
