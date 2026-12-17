//go:build linux

package agent

import (
	"testing"
	"time"

	"github.com/asc/sax/engine/saxvm/proto"
)

// Setting the clock for real would set the test machine's: only what's
// refused is tested here (vm-init.sh's VMs get the real thing).
func TestSetTimeRefusesBadFrames(t *testing.T) {
	for name, b := range map[string][]byte{
		"short": {1, 2},
		"1970":  proto.TimeBytes(time.Unix(0, 0)),
	} {
		if err := setTime(b); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
