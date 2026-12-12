// Package binfmt registers user-mode emulators for foreign-architecture
// binaries with the kernel's binfmt_misc, so containers and builds for
// linux/amd64 (and others) run on the arm64 guest: Rosetta for x86-64
// when the Mac shares it, else QEMU.
package binfmt

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Emulator is one binfmt_misc entry. Magic and Mask match the ELF
// header (e_ident, e_type, e_machine) in the kernel's \x escapes; the
// values are QEMU's (scripts/qemu-binfmt-conf.sh), as tonistiigi/binfmt
// registers them.
type Emulator struct {
	Name        string // entry name under binfmt_misc
	Arch        string // what it runs (for logs)
	Interpreter string
	Magic, Mask string
	Flags       string // binfmt_misc flags; see Line
}

const (
	x86_64Magic = `\x7fELF\x02\x01\x01\x00\x00\x00\x00\x00\x00\x00\x00\x00\x02\x00\x3e\x00`
	x86_64Mask  = `\xff\xff\xff\xff\xff\xfe\xfe\x00\xff\xff\xff\xff\xff\xff\xff\xff\xfe\xff\xff\xff`
)

// Rosetta runs x86-64 binaries through Apple's Rosetta in a VZ guest.
func Rosetta(dir string) Emulator {
	return Emulator{Name: "rosetta", Arch: "x86-64", Interpreter: filepath.Join(dir, "rosetta"), Magic: x86_64Magic, Mask: x86_64Mask, Flags: "CF"}
}

// QEMU is the QEMU user-mode emulators in dir for an arm64 host; x86-64
// is left out when Rosetta takes it.
func QEMU(dir string, withX86_64 bool) []Emulator { return QEMUFor("arm64", dir, withX86_64) }

// QEMUFor is the QEMU user-mode emulators in dir for a host of
// architecture goarch (arm64: the Mac's VM; amd64: WSL), leaving out what
// the host runs itself. withX86_64: whether x86-64 needs QEMU (no Rosetta).
func QEMUFor(goarch, dir string, withX86_64 bool) []Emulator {
	q := func(name, arch, magic, mask string) Emulator {
		return Emulator{Name: name, Arch: arch, Interpreter: filepath.Join(dir, name), Magic: magic, Mask: mask, Flags: "PCF"}
	}
	var out []Emulator
	if goarch == "amd64" {
		out = append(out, q("qemu-aarch64", "arm64",
			`\x7fELF\x02\x01\x01\x00\x00\x00\x00\x00\x00\x00\x00\x00\x02\x00\xb7\x00`,
			`\xff\xff\xff\xff\xff\xff\xff\x00\xff\xff\xff\xff\xff\xff\xff\xff\xfe\xff\xff\xff`))
	} else {
		if withX86_64 {
			out = append(out, q("qemu-x86_64", "x86-64", x86_64Magic, x86_64Mask))
		}
		out = append(out, q("qemu-i386", "386",
			`\x7fELF\x01\x01\x01\x00\x00\x00\x00\x00\x00\x00\x00\x00\x02\x00\x03\x00`,
			`\xff\xff\xff\xff\xff\xfe\xfe\x00\xff\xff\xff\xff\xff\xff\xff\xff\xfe\xff\xff\xff`))
	}
	return append(out,
		q("qemu-arm", "arm",
			`\x7fELF\x01\x01\x01\x00\x00\x00\x00\x00\x00\x00\x00\x00\x02\x00\x28\x00`,
			`\xff\xff\xff\xff\xff\xff\xff\x00\xff\xff\xff\xff\xff\xff\xff\xff\xfe\xff\xff\xff`),
		q("qemu-riscv64", "riscv64",
			`\x7fELF\x02\x01\x01\x00\x00\x00\x00\x00\x00\x00\x00\x00\x02\x00\xf3\x00`,
			`\xff\xff\xff\xff\xff\xff\xff\x00\xff\xff\xff\xff\xff\xff\xff\xff\xfe\xff\xff\xff`),
		q("qemu-ppc64le", "ppc64le",
			`\x7fELF\x02\x01\x01\x00\x00\x00\x00\x00\x00\x00\x00\x00\x02\x00\x15\x00`,
			`\xff\xff\xff\xff\xff\xff\xff\x00\xff\xff\xff\xff\xff\xff\xff\xff\xfe\xff\xff\x00`),
		q("qemu-s390x", "s390x",
			`\x7fELF\x02\x02\x01\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x02\x00\x16`,
			`\xff\xff\xff\xff\xff\xff\xff\x00\xff\xff\xff\xff\xff\xff\xff\xff\xff\xfe\xff\xff`),
	)
}

// Line is e's registration string. Flags: C runs setuid binaries with
// their own credentials; F opens the interpreter now, so containers in
// other mount namespaces can use it; P (QEMU) passes the program's own
// argv[0], which these QEMU builds expect (busybox needs it to pick its
// applet).
func (e Emulator) Line() string {
	return fmt.Sprintf(":%s:M:0:%s:%s:%s:%s", e.Name, e.Magic, e.Mask, e.Interpreter, e.Flags)
}

// Register adds each emulator whose interpreter exists to the binfmt_misc
// mount at dir. It returns those registered (or already there) and the
// errors of the rest; a missing interpreter is skipped silently.
func Register(dir string, emus []Emulator) ([]Emulator, error) {
	var done []Emulator
	var errs []error
	for _, e := range emus {
		if _, err := os.Stat(e.Interpreter); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, e.Name)); err == nil {
			done = append(done, e) // registered already
			continue
		}
		if err := writeRegister(filepath.Join(dir, "register"), e.Line()); err != nil {
			errs = append(errs, fmt.Errorf("register %s (%s): %w", e.Name, e.Arch, err))
			continue
		}
		done = append(done, e)
	}
	return done, errors.Join(errs...)
}

// writeRegister writes one line in one write, as binfmt_misc needs.
func writeRegister(path, line string) error {
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, werr := f.Write([]byte(line))
	cerr := f.Close()
	return errors.Join(werr, cerr)
}
