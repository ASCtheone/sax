package networks

import (
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeIPTables keeps rules per chain in order and answers -C, -I and -D.
type fakeIPTables struct {
	chains map[string][]string
	calls  []string
	failOn string
}

func (f *fakeIPTables) run(args ...string) ([]byte, error) {
	f.calls = append(f.calls, strings.Join(args, " "))
	if f.failOn != "" && slices.Contains(args, f.failOn) {
		return []byte("boom"), errors.New("exit status 1")
	}
	if args[0] != "-w" {
		return nil, errors.New("no -w")
	}
	op, chain := args[1], args[2]
	switch op {
	case "-I":
		pos := 0
		for _, c := range args[3] {
			pos = pos*10 + int(c-'0')
		}
		rule := strings.Join(args[4:], " ")
		r := f.chains[chain]
		f.chains[chain] = slices.Insert(r, pos-1, rule)
	case "-C", "-D":
		rule := strings.Join(args[3:], " ")
		i := slices.Index(f.chains[chain], rule)
		if i < 0 {
			return []byte("Bad rule"), errors.New("exit status 1")
		}
		if op == "-D" {
			f.chains[chain] = slices.Delete(f.chains[chain], i, i+1)
		}
	}
	return nil, nil
}

func sysctlDir(t *testing.T, bridge string) string {
	t.Helper()
	dir := t.TempDir()
	if bridge != "" {
		if err := os.MkdirAll(filepath.Join(dir, bridge), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestIPTablesIsolateAndRelease(t *testing.T) {
	f := &fakeIPTables{chains: map[string][]string{"INPUT": {"-j ACCEPT-HOST"}, "FORWARD": {"-j DOCKER"}}}
	dir := sysctlDir(t, "br-x")
	ipt := IPTables{Run: f.run, SysctlDir: dir}
	r := SandboxRules{Bridge: "br-x", Gateway: netip.MustParseAddr("10.5.0.1"), ProxyPort: "3128", DNSPort: "53"}
	for i := 0; i < 2; i++ { // idempotent: a second run (engine restart) keeps one copy in order
		if err := ipt.Isolate(r); err != nil {
			t.Fatal(err)
		}
	}
	wantIn := []string{
		"-i br-x -d 10.5.0.1 -p tcp --dport 3128 -j ACCEPT",
		"-i br-x -d 10.5.0.1 -p udp --dport 53 -j ACCEPT",
		"-i br-x -d 10.5.0.1 -p tcp --dport 53 -j ACCEPT",
		"-i br-x -j DROP",
		"-j ACCEPT-HOST",
	}
	wantFwd := []string{"-i br-x -j DROP", "-o br-x -j DROP", "-j DOCKER"}
	if !slices.Equal(f.chains["INPUT"], wantIn) || !slices.Equal(f.chains["FORWARD"], wantFwd) {
		t.Fatalf("INPUT %q\nFORWARD %q", f.chains["INPUT"], f.chains["FORWARD"])
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "br-x", "disable_ipv6")); string(b) != "1\n" {
		t.Fatalf("disable_ipv6 = %q", b)
	}
	if err := ipt.Release(r); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.chains["INPUT"], []string{"-j ACCEPT-HOST"}) || !slices.Equal(f.chains["FORWARD"], []string{"-j DOCKER"}) {
		t.Fatalf("after release: %v", f.chains)
	}
}

func TestIPTablesErrors(t *testing.T) {
	r := SandboxRules{Bridge: "br-x", Gateway: netip.MustParseAddr("10.5.0.1"), ProxyPort: "3128", DNSPort: "53"}
	f := &fakeIPTables{chains: map[string][]string{}, failOn: "-I"}
	if err := (IPTables{Run: f.run, SysctlDir: sysctlDir(t, "br-x")}).Isolate(r); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("insert failure = %v", err)
	}
	if err := (IPTables{Run: f.run, SysctlDir: sysctlDir(t, "")}).Isolate(r); err == nil || !strings.Contains(err.Error(), "no such interface") {
		t.Fatalf("missing bridge = %v", err)
	}
	noV6 := filepath.Join(t.TempDir(), "none")
	f2 := &fakeIPTables{chains: map[string][]string{}}
	if err := (IPTables{Run: f2.run, SysctlDir: noV6}).Isolate(r); err != nil {
		t.Fatalf("a host without IPv6 needs no sysctl: %v", err)
	}
	f3 := &fakeIPTables{chains: map[string][]string{"INPUT": {"-i br-x -j DROP"}}, failOn: "-D"}
	if err := (IPTables{Run: f3.run}).Release(r); err == nil {
		t.Fatal("a failed delete must be reported")
	}
}

func TestIPTablesRealBinaryMissing(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if _, err := (IPTables{}).run("-w", "-L"); err == nil {
		t.Fatal("no iptables binary must fail")
	}
}

func TestHostAddrs(t *testing.T) {
	addrs := hostAddrs()
	if !slices.ContainsFunc(addrs, func(p netip.Prefix) bool { return p.Addr().IsLoopback() && p.IsSingleIP() }) {
		t.Fatalf("host addresses lack loopback: %v", addrs)
	}
}
