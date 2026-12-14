//go:build linux

package agent

import (
	"os"
	"strings"
	"testing"

	"github.com/asc/sax/engine/saxvm/proto"
)

func status(t *testing.T, r result, field string) string {
	t.Helper()
	for _, l := range strings.Split(r.stdout, "\n") {
		if v, ok := strings.CutPrefix(l, field+":"); ok {
			return strings.TrimSpace(v)
		}
	}
	t.Fatalf("no %s in %q (stderr %q, error %q)", field, r.stdout, r.stderr, r.errText)
	return ""
}

func TestExecLimits(t *testing.T) {
	mask := uint32(0o077)
	r := runReq(t, proto.Request{
		Args: []string{"sh", "-c", "cat /proc/self/status; echo Umask2: $(umask); echo Files: $(ulimit -n)"},
		Caps: &proto.Caps{
			Bounding: []string{"CAP_CHOWN", "CAP_KILL"}, Effective: []string{"CAP_CHOWN"},
			Permitted: []string{"CAP_CHOWN"}, Inheritable: []string{"CAP_CHOWN"},
		},
		NoNewPrivs: true, Umask: &mask,
		Rlimits: []proto.Rlimit{{Type: "RLIMIT_NOFILE", Hard: 64, Soft: 32}},
	}, nil)
	if r.exit != 0 {
		t.Fatalf("%+v", r)
	}
	if got := status(t, r, "NoNewPrivs"); got != "1" {
		t.Errorf("NoNewPrivs %s", got)
	}
	if got := status(t, r, "Files"); got != "32" {
		t.Errorf("nofile %s", got)
	}
	if got := status(t, r, "Umask2"); got != "0077" {
		t.Errorf("umask %s", got)
	}
	if os.Geteuid() != 0 {
		return // dropping the bounding set needs CAP_SETPCAP
	}
	if got := status(t, r, "CapBnd"); got != "0000000000000021" {
		t.Errorf("bounding %s", got)
	}
	// sh runs with no file capabilities: what it keeps is inheritable∩...
	if got := status(t, r, "CapInh"); got != "0000000000000001" {
		t.Errorf("inheritable %s", got)
	}
}

func TestExecHelperFails(t *testing.T) {
	r := runReq(t, proto.Request{Args: []string{"sh"}, Caps: &proto.Caps{Bounding: []string{"CAP_NOPE"}}}, nil)
	if r.exit != 127 || !strings.Contains(r.stderr, "unknown capability") {
		t.Fatalf("%+v", r)
	}
	r = runReq(t, proto.Request{Args: []string{"sh"}, Rlimits: []proto.Rlimit{{Type: "RLIMIT_NOPE"}}}, nil)
	if r.exit != 127 || !strings.Contains(r.stderr, "unknown rlimit") {
		t.Fatalf("%+v", r)
	}
}

func TestCapNames(t *testing.T) {
	if capByName["CAP_SYS_ADMIN"] != 21 || capName(40) != "CAP_CHECKPOINT_RESTORE" || capName(99) != "capability 99" {
		t.Fatal("capability table")
	}
	if lastCap() < 30 {
		t.Fatalf("last cap %d", lastCap())
	}
}
