package containerd

import (
	"os"
	"testing"
)

// TestMain runs the package's tests on a host without AppArmor or
// SELinux, whatever the machine has; tests that need them set them
// (fakeHost).
func TestMain(m *testing.M) {
	apparmorSupported = func() bool { return false }
	selinuxEnabled = func() bool { return false }
	rootless = func() bool { return false }
	os.Exit(m.Run())
}
