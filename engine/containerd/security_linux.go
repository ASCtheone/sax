package containerd

import (
	"bufio"
	"os"
	"strings"

	capparmor "github.com/containerd/containerd/v2/contrib/apparmor"
	mseccomp "github.com/moby/profiles/seccomp"
	specs "github.com/opencontainers/runtime-spec/specs-go"
)

// loadAppArmorProfile generates and loads the named default profile with
// apparmor_parser.
func loadAppArmorProfile(name string) error { return capparmor.LoadDefaultProfile(name) }

// apparmorProfileLoaded reports whether the kernel has the named profile.
func apparmorProfileLoaded(name string) bool {
	f, err := os.Open("/sys/kernel/security/apparmor/profiles")
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		// "name (mode)"
		if n, _, _ := strings.Cut(sc.Text(), " ("); n == name {
			return true
		}
	}
	return false
}

// loadSeccompProfile reads a profile in Docker's format for this spec.
func loadSeccompProfile(body string, s *specs.Spec) (*specs.LinuxSeccomp, error) {
	return mseccomp.LoadProfile(body, s)
}
