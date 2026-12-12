package machine

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Assets are the files needed to boot a machine.
type Assets struct {
	Helper string // sax-machine (signed, owns the VM)
	Kernel string // vmlinux
	Initrd string // initrd.gz with sax-init
	Image  string // rootfs.erofs guest root filesystem
}

const helperName = "sax-machine"

// AssetsDir is where machine assets live: $SAX_MACHINE_ASSETS, else
// ~/.sax/machine.
func AssetsDir(getenv func(string) string) string {
	if d := getenv("SAX_MACHINE_ASSETS"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".sax", "machine")
	}
	return filepath.Join(home, ".sax", "machine")
}

// FindAssets locates the helper and boot files. The helper is
// $SAX_MACHINE_BIN, else sax-machine in the assets dir, else next to the
// sax executable (exe), else on PATH.
func FindAssets(getenv func(string) string, exe string) (Assets, error) {
	dir := AssetsDir(getenv)
	if goos == "windows" {
		return findWSLAssets(dir, exe)
	}
	a := Assets{
		Kernel: filepath.Join(dir, "vmlinux"),
		Initrd: filepath.Join(dir, "initrd.gz"),
		Image:  filepath.Join(dir, "rootfs.erofs"),
		Helper: findHelper(getenv, dir, exe),
	}
	var missing []string
	for _, p := range []string{a.Kernel, a.Initrd, a.Image} {
		if !isFile(p) {
			missing = append(missing, p)
		}
	}
	if a.Helper == "" {
		missing = append(missing, helperName+" (in "+dir+", next to sax, or on PATH)")
	}
	if len(missing) > 0 {
		return a, fmt.Errorf("container machine assets missing:\n  %s\n"+
			"build them from a sax checkout with machine/build.sh, machine/build-image.sh, then machine/install-dev.sh",
			strings.Join(missing, "\n  "))
	}
	return a, nil
}

// findWSLAssets: on Windows sax.exe (exe) is the helper and the machine
// is the WSL distro imported from the tarball in dir.
func findWSLAssets(dir, exe string) (Assets, error) {
	a := Assets{Helper: exe, Image: filepath.Join(dir, wslImage())}
	if !isFile(a.Image) {
		return a, fmt.Errorf("container machine distro missing: %s\n"+
			"download it from the sax guest image release, or build it with machine/build-wsl.sh", a.Image)
	}
	return a, nil
}

func findHelper(getenv func(string) string, dir, exe string) string {
	return findBinary(getenv, "SAX_MACHINE_BIN", dir, exe, helperName)
}

// buildHelperName runs builds on the machine's BuildKit (sax cm build).
const buildHelperName = "sax-build"

// FindBuildHelper locates sax-build like the machine helper: $SAX_BUILD_BIN,
// else in the assets dir, next to sax (exe), or on PATH.
func FindBuildHelper(getenv func(string) string, exe string) (string, error) {
	dir := AssetsDir(getenv)
	if p := findBinary(getenv, "SAX_BUILD_BIN", dir, exe, buildHelperName); p != "" {
		return p, nil
	}
	return "", fmt.Errorf("%s not found (in %s, next to sax, or on PATH): build it with machine/build.sh, then machine/install-dev.sh",
		buildHelperName, dir)
}

// findBinary is $envVar, else name in dir, next to exe, or on PATH.
func findBinary(getenv func(string) string, envVar, dir, exe, name string) string {
	if p := getenv(envVar); p != "" && isFile(p) {
		return p
	}
	for _, p := range []string{filepath.Join(dir, name), filepath.Join(filepath.Dir(exe), name)} {
		if isFile(p) {
			return p
		}
	}
	if getenv("PATH") == "" {
		return ""
	}
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	return ""
}

func isFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}
