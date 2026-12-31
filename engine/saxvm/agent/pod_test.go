//go:build linux

package agent

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/asc/sax/engine/saxvm/proto"
)

func memberJSON(t *testing.T, m proto.Member) []byte {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestAdmitMember(t *testing.T) {
	a := &agent{root: "/r", ready: true, lastCap: 40, pod: true,
		members: map[string]*member{"m1": {root: "/share/c/0/rootfs", cgroup: "/cg/sax-m1"}}}
	ad, err := a.admit("m1", "init")
	if err != nil || ad.root != "/share/c/0/rootfs" || ad.cgroup != "/cg/sax-m1" || ad.lastCap != 40 {
		t.Fatal(ad, err)
	}
	if _, err := a.admit("m1", "init"); err == nil {
		t.Fatal("a member's second init admitted")
	}
	if _, err := a.admit("m1", "exec-1"); err != nil {
		t.Fatal(err)
	}
	// the sandbox's own init is separate from the member's
	if ad, err := a.admit("", "init"); err != nil || ad.root != "/r" || ad.cgroup != "" {
		t.Fatal(ad, err)
	}
	if _, err := a.admit("nope", "exec-1"); err == nil || !strings.Contains(err.Error(), "not in this VM") {
		t.Fatal(err)
	}
}

func TestAddMemberRefused(t *testing.T) {
	good := proto.Member{ID: "m1", Dir: proto.MemberDir(0)}
	for name, tc := range map[string]struct {
		a    *agent
		b    []byte
		want string
	}{
		"not json":   {&agent{pod: true, ready: true}, []byte("{"), "decode"},
		"invalid":    {&agent{pod: true, ready: true}, memberJSON(t, proto.Member{ID: "../x", Dir: "c/0"}), "member id"},
		"not a pod":  {&agent{ready: true}, memberJSON(t, good), "not a pod"},
		"not set up": {&agent{pod: true}, memberJSON(t, good), "not a pod"},
		"twice":      {&agent{pod: true, ready: true, members: map[string]*member{"m1": {}}}, memberJSON(t, good), "already"},
	} {
		if err := tc.a.member(proto.TypeAdd, tc.b); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

func TestRemoveMember(t *testing.T) {
	a := &agent{pod: true, ready: true}
	if err := a.member(proto.TypeRemove, memberJSON(t, proto.Member{ID: "gone"})); err != nil {
		t.Fatal(err)
	}
	if err := a.member(proto.TypeRemove, memberJSON(t, proto.Member{ID: "a/b"})); err == nil {
		t.Fatal("a path as an id")
	}
	if err := a.member(proto.TypeRemove, []byte("{")); err == nil {
		t.Fatal("bad json")
	}
	// a member whose root is not a mount and whose cgroup is a plain
	// directory: both go
	cg := filepath.Join(t.TempDir(), "sax-m1")
	if err := os.Mkdir(cg, 0o755); err != nil {
		t.Fatal(err)
	}
	a.members = map[string]*member{"m1": {root: t.TempDir(), cgroup: cg}}
	if err := a.member(proto.TypeRemove, memberJSON(t, proto.Member{ID: "m1"})); err != nil && !strings.Contains(err.Error(), "unmount") {
		t.Fatal(err)
	}
	if _, ok := a.members["m1"]; ok {
		t.Fatal("member kept")
	}
	if _, err := os.Stat(cg); !os.IsNotExist(err) {
		t.Fatalf("cgroup kept: %v", err)
	}
}

func TestReply(t *testing.T) {
	var got []byte
	var typ byte
	send := func(t byte, b []byte) { typ, got = t, b }
	reply(send, nil)
	if typ != proto.TypeOK {
		t.Fatal(typ)
	}
	reply(send, os.ErrNotExist)
	if typ != proto.TypeError || !strings.Contains(string(got), "not exist") {
		t.Fatal(typ, string(got))
	}
}

func TestCgroupHelpers(t *testing.T) {
	root := t.TempDir()
	dir, err := newCgroup(root, "m1")
	if err != nil || dir != filepath.Join(root, "sax-m1") {
		t.Fatal(dir, err)
	}
	if again, err := newCgroup(root, "m1"); err != nil || again != dir {
		t.Fatal(again, err)
	}
	if _, err := newCgroup(filepath.Join(root, "missing", "deeper"), "x"); err == nil {
		t.Fatal("cgroup under a missing directory")
	}
	// a process listed in cgroup.procs gets the signal
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	procs := filepath.Join(dir, "cgroup.procs")
	if err := os.WriteFile(procs, []byte(strconv.Itoa(cmd.Process.Pid)+"\n1\nbad\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pids, err := cgroupPids(dir)
	if err != nil || len(pids) != 1 || pids[0] != cmd.Process.Pid {
		t.Fatal(pids, err)
	}
	killCgroup(dir) // no cgroup.kill here: one by one
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("sleep wasn't killed")
		}
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("sleep still runs")
	}
	if _, err := cgroupPids(root); err == nil {
		t.Fatal("pids of a directory without cgroup.procs")
	}
	// a cgroup that won't go (here: not empty) fails after the drain
	if err := removeCgroup(dir, 50*time.Millisecond); err == nil {
		t.Fatal("removed a directory with files")
	}
	if err := removeCgroup("", time.Second); err != nil {
		t.Fatal(err)
	}
	if err := removeCgroup(filepath.Join(root, "gone"), time.Second); err != nil {
		t.Fatal(err)
	}
	if err := writeExisting(filepath.Join(root, "nofile"), "1"); err == nil {
		t.Fatal("wrote a file that wasn't there")
	}
}

func TestDeliverToCgroup(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "cgroup.procs"), []byte(strconv.Itoa(cmd.Process.Pid)), 0o644); err != nil {
		t.Fatal(err)
	}
	deliver(0, -15, dir) // kill --all: the cgroup's processes
	if err := cmd.Wait(); err == nil {
		t.Fatal("sleep wasn't signalled")
	}
}
