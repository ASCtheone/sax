//go:build linux

package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	specs "github.com/opencontainers/runtime-spec/specs-go"
	"golang.org/x/net/bpf"

	"github.com/asc/sax/engine/saxvm/proto"
	"github.com/asc/sax/engine/saxvm/seccomp"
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

// The container's seccomp filter applies to its processes: here mkdir is
// refused with EACCES (with and without no_new_privs).
func TestExecSeccomp(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("installing a filter without no_new_privs needs root")
	}
	errno := uint(13)
	f, err := seccomp.Compile(&specs.LinuxSeccomp{DefaultAction: specs.ActAllow, Syscalls: []specs.LinuxSyscall{
		{Names: []string{"mkdir", "mkdirat"}, Action: specs.ActErrno, ErrnoRet: &errno},
	}}, seccomp.Native)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, nnp := range []bool{false, true} {
		p := &process{filter: f}
		r := runWith(t, p, proto.Request{Args: []string{"mkdir", dir + "/x"}, NoNewPrivs: nnp})
		if r.exit == 0 || !strings.Contains(r.stderr, "ermission denied") {
			t.Fatalf("no_new_privs %v: %+v", nnp, r)
		}
	}
	if r := runReq(t, proto.Request{Args: []string{"mkdir", dir + "/y"}}, nil); r.exit != 0 {
		t.Fatalf("without a filter: %+v", r)
	}
}

// A missing working directory is created, as runc does.
func TestExecCreatesCwd(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new", "wd")
	r := runReq(t, proto.Request{Args: []string{"pwd"}, Cwd: dir}, nil)
	if r.exit != 0 || strings.TrimSpace(r.stdout) != dir {
		t.Fatalf("%+v", r)
	}
}

// A seccomp program larger than an environment variable may be still
// reaches the helper (it is sent over a pipe).
func TestExecLargeFilter(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("installing a filter without no_new_privs needs root")
	}
	prog := make([]bpf.RawInstruction, 0, 3900)
	for len(prog) < 3899 {
		prog = append(prog, bpf.RawInstruction{Op: 0x20}) // ld [0]
	}
	prog = append(prog, bpf.RawInstruction{Op: 0x06, K: 0x7fff0000}) // ret allow
	p := &process{filter: &seccomp.Filter{Program: prog}}
	r := runWith(t, p, proto.Request{Args: []string{"echo", "ok"}})
	if r.exit != 0 || r.stdout != "ok\n" {
		t.Fatalf("%+v", r)
	}
}
