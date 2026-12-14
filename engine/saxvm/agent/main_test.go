//go:build linux

package agent

import (
	"os"
	"testing"
)

// The tests' processes start through the exec helper: the test binary is
// the agent here.
func TestMain(m *testing.M) {
	if IsExec() {
		ExecMain()
	}
	os.Exit(m.Run())
}
