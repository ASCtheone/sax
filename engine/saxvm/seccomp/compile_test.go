package seccomp

import (
	"encoding/binary"
	"strings"
	"testing"

	specs "github.com/opencontainers/runtime-spec/specs-go"
	"golang.org/x/net/bpf"
)

// run executes f for a syscall the way the kernel would: seccomp_data's
// 32-bit words, written big-endian because x/net/bpf's VM loads that way.
func run(t *testing.T, f *Filter, arch uint32, nr uint32, args ...uint64) uint32 {
	t.Helper()
	ins := make([]bpf.Instruction, len(f.Program))
	for i, r := range f.Program {
		ins[i] = r.Disassemble()
	}
	vm, err := bpf.NewVM(ins)
	if err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 64)
	binary.BigEndian.PutUint32(data[offNr:], nr)
	binary.BigEndian.PutUint32(data[offArch:], arch)
	for i, a := range args {
		binary.BigEndian.PutUint32(data[offArgs+8*i:], uint32(a))
		binary.BigEndian.PutUint32(data[offArgs+8*i+4:], uint32(a>>32))
	}
	out, err := vm.Run(data)
	if err != nil {
		t.Fatal(err)
	}
	return uint32(out)
}

func nr(t *testing.T, a Arch, name string) uint32 {
	t.Helper()
	n, ok := a.Syscall(name)
	if !ok {
		t.Fatalf("no %s on %s", name, a.Name)
	}
	return n
}

func compile(t *testing.T, s *specs.LinuxSeccomp, a Arch) *Filter {
	t.Helper()
	f, err := Compile(s, a)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func uptr(v uint) *uint { return &v }

func TestDefaultAndNames(t *testing.T) {
	for _, a := range []Arch{AMD64, ARM64} {
		f := compile(t, &specs.LinuxSeccomp{
			DefaultAction: specs.ActErrno, DefaultErrnoRet: uptr(38),
			Syscalls: []specs.LinuxSyscall{
				{Names: []string{"read", "write", "no_such_call"}, Action: specs.ActAllow},
				{Names: []string{"mkdirat"}, Action: specs.ActErrno, ErrnoRet: uptr(13)},
				{Names: []string{"getpid"}, Action: specs.ActErrno, ErrnoRet: uptr(38)}, // = default: skipped
				{Names: []string{"kill"}, Action: specs.ActKillProcess},
			},
		}, a)
		for name, want := range map[string]uint32{
			"read": retAllow, "write": retAllow, "mkdirat": retErrno | 13, "getpid": retErrno | 38,
			"openat": retErrno | 38, "kill": retKillProcess,
		} {
			if got := run(t, f, a.Audit, nr(t, a, name)); got != want {
				t.Errorf("%s %s: %#x, want %#x", a.Name, name, got, want)
			}
		}
		// another ABI is killed
		if got := run(t, f, 0x40000003, nr(t, a, "read")); got != retKillProcess {
			t.Errorf("%s foreign arch: %#x", a.Name, got)
		}
	}
	// even with a deny-list profile (default ALLOW)
	f := compile(t, &specs.LinuxSeccomp{DefaultAction: specs.ActAllow, Syscalls: []specs.LinuxSyscall{{Names: []string{"unshare"}, Action: specs.ActErrno}}}, AMD64)
	if got := run(t, f, AMD64.Audit, 0x40000000|nr(t, AMD64, "unshare")); got != retKillProcess {
		t.Errorf("x32 unshare: %#x", got)
	}
	if got := run(t, f, 0x40000003, 310); got != retKillProcess {
		t.Errorf("i386 under an allow default: %#x", got)
	}
	if got := run(t, f, AMD64.Audit, nr(t, AMD64, "unshare")); got != retErrno|errnoEPERM {
		t.Errorf("unshare: %#x", got)
	}
}

func TestArgs(t *testing.T) {
	big := uint64(0x1_0000_0005)
	rule := func(op specs.LinuxSeccompOperator, v, v2 uint64) *Filter {
		return compile(t, &specs.LinuxSeccomp{DefaultAction: specs.ActErrno, Syscalls: []specs.LinuxSyscall{{
			Names: []string{"personality"}, Action: specs.ActAllow,
			Args: []specs.LinuxSeccompArg{{Index: 1, Value: v, ValueTwo: v2, Op: op}},
		}}}, AMD64)
	}
	p := nr(t, AMD64, "personality")
	for _, tc := range []struct {
		op    specs.LinuxSeccompOperator
		v, v2 uint64
		yes   []uint64
		no    []uint64
	}{
		{specs.OpEqualTo, big, 0, []uint64{big}, []uint64{5, 0x1_0000_0000, big + 1}},
		{specs.OpNotEqual, big, 0, []uint64{5, 0x1_0000_0000, 0}, []uint64{big}},
		{specs.OpMaskedEqual, 0xff00_0000_00ff, 0x1200_0000_0034, []uint64{0x12ab_cdef_0034, 0x1200_0000_ff34}, []uint64{0x1300_0000_0034, 0x1200_0000_0035}},
		{specs.OpGreaterThan, big, 0, []uint64{big + 1, 0x2_0000_0000}, []uint64{big, 6, 0x1_0000_0004}},
		{specs.OpGreaterEqual, big, 0, []uint64{big, 0x2_0000_0000}, []uint64{big - 1, 0xffff_ffff}},
		{specs.OpLessThan, big, 0, []uint64{big - 1, 0xffff_ffff, 0}, []uint64{big, 0x2_0000_0000, 0x1_0000_0006}},
		{specs.OpLessEqual, big, 0, []uint64{big, 7}, []uint64{big + 1, 0x2_0000_0000}},
	} {
		f := rule(tc.op, tc.v, tc.v2)
		for _, v := range tc.yes {
			if got := run(t, f, AMD64.Audit, p, 0, v); got != retAllow {
				t.Errorf("%s %#x: %#x, want allow", tc.op, v, got)
			}
		}
		for _, v := range tc.no {
			if got := run(t, f, AMD64.Audit, p, 0, v); got != retErrno|errnoEPERM {
				t.Errorf("%s %#x: %#x, want errno", tc.op, v, got)
			}
		}
		// a different syscall after an argument rule still matches its own
		if got := run(t, f, AMD64.Audit, nr(t, AMD64, "read"), 0, tc.yes[0]); got != retErrno|errnoEPERM {
			t.Errorf("%s read: %#x", tc.op, got)
		}
	}
}

// Several arguments must all match; a later rule for the same syscall is
// still tried when an earlier one doesn't match.
func TestRules(t *testing.T) {
	f := compile(t, &specs.LinuxSeccomp{DefaultAction: specs.ActErrno, Syscalls: []specs.LinuxSyscall{
		{Names: []string{"socket"}, Action: specs.ActAllow, Args: []specs.LinuxSeccompArg{
			{Index: 0, Value: 2, Op: specs.OpEqualTo}, {Index: 1, Value: 1, Op: specs.OpEqualTo},
		}},
		{Names: []string{"socket"}, Action: specs.ActLog, Args: []specs.LinuxSeccompArg{{Index: 0, Value: 40, Op: specs.OpEqualTo}}},
		{Names: []string{"read"}, Action: specs.ActTrap},
	}}, ARM64)
	s := nr(t, ARM64, "socket")
	for _, tc := range []struct {
		args []uint64
		want uint32
	}{{[]uint64{2, 1}, retAllow}, {[]uint64{2, 2}, retErrno | 1}, {[]uint64{40, 9}, retLog}, {[]uint64{3, 1}, retErrno | 1}} {
		if got := run(t, f, ARM64.Audit, s, tc.args...); got != tc.want {
			t.Errorf("socket%v: %#x, want %#x", tc.args, got, tc.want)
		}
	}
	if got := run(t, f, ARM64.Audit, nr(t, ARM64, "read")); got != retTrap {
		t.Errorf("read: %#x", got)
	}
}

// A profile allowing every syscall by name (Docker's default is about
// this size) assembles: no jump is long.
func TestLargeProfile(t *testing.T) {
	for _, a := range []Arch{AMD64, ARM64} {
		var names []string
		for n := range a.nums {
			if n != "ptrace" {
				names = append(names, n)
			}
		}
		f := compile(t, &specs.LinuxSeccomp{DefaultAction: specs.ActErrno, Syscalls: []specs.LinuxSyscall{
			{Names: names, Action: specs.ActAllow},
			{Names: []string{"clone"}, Action: specs.ActTrace, Args: []specs.LinuxSeccompArg{{Index: 0, Value: 0x7e020000, Op: specs.OpMaskedEqual}}},
		}}, a)
		if len(f.Program) < 600 {
			t.Fatalf("%s: %d instructions", a.Name, len(f.Program))
		}
		if got := run(t, f, 0xdead, nr(t, a, "read")); got != retKillProcess {
			t.Errorf("%s foreign: %#x", a.Name, got)
		}
		if got := run(t, f, a.Audit, nr(t, a, "ptrace")); got != retErrno|errnoEPERM {
			t.Errorf("%s ptrace: %#x", a.Name, got)
		}
		if got := run(t, f, a.Audit, nr(t, a, "write")); got != retAllow {
			t.Errorf("%s write: %#x", a.Name, got)
		}
	}
}

func TestCompileErrors(t *testing.T) {
	for name, s := range map[string]*specs.LinuxSeccomp{
		"notify":  {DefaultAction: specs.ActAllow, Syscalls: []specs.LinuxSyscall{{Names: []string{"read"}, Action: specs.ActNotify}}},
		"default": {DefaultAction: "SCMP_ACT_NOPE"},
		"errno":   {DefaultAction: specs.ActErrno, DefaultErrnoRet: uptr(1 << 20)},
		"op":      {DefaultAction: specs.ActErrno, Syscalls: []specs.LinuxSyscall{{Names: []string{"read"}, Action: specs.ActAllow, Args: []specs.LinuxSeccompArg{{Op: "SCMP_CMP_NOPE"}}}}},
		"index":   {DefaultAction: specs.ActErrno, Syscalls: []specs.LinuxSyscall{{Names: []string{"read"}, Action: specs.ActAllow, Args: []specs.LinuxSeccompArg{{Index: 6, Op: specs.OpEqualTo}}}}},
		"flag":    {DefaultAction: specs.ActErrno, Flags: []specs.LinuxSeccompFlag{"SECCOMP_FILTER_FLAG_NOPE"}},
	} {
		if _, err := Compile(s, AMD64); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	f := compile(t, &specs.LinuxSeccomp{DefaultAction: specs.ActAllow, Flags: []specs.LinuxSeccompFlag{specs.LinuxSeccompFlagLog, specs.LinuxSeccompFlagSpecAllow}}, AMD64)
	if f.Flags != 6 {
		t.Errorf("flags %d", f.Flags)
	}
	for _, act := range []specs.LinuxSeccompAction{specs.ActKill, specs.ActKillThread, specs.ActTrace} {
		if _, err := action(act, nil); err != nil {
			t.Error(err)
		}
	}
	if !strings.HasPrefix(Native.Name, "SCMP_ARCH_") {
		t.Error(Native.Name)
	}
}
