package seccomp

import (
	"errors"
	"fmt"
	"sort"

	specs "github.com/opencontainers/runtime-spec/specs-go"
	"golang.org/x/net/bpf"
)

// seccomp_data offsets (linux/seccomp.h): nr, arch, then the arguments as
// 64-bit values; the guests are little-endian.
const (
	offNr   = 0
	offArch = 4
	offArgs = 16
)

// Return values (SECCOMP_RET_*).
const (
	retKillProcess = 0x80000000
	retKillThread  = 0x00000000
	retTrap        = 0x00030000
	retErrno       = 0x00050000
	retTrace       = 0x7ff00000
	retLog         = 0x7ffc0000
	retAllow       = 0x7fff0000
	// errnoEPERM is ERRNO's default (as libseccomp's SCMP_ACT_ERRNO)
	errnoEPERM = 1
)

// maxProgram is the kernel's limit (BPF_MAXINSNS).
const maxProgram = 4096

// Filter is a compiled profile: the program and the seccomp(2) flags.
type Filter struct {
	Program []bpf.RawInstruction `json:"program"`
	Flags   uint                 `json:"flags,omitempty"`
}

// Compile turns s into a filter for arch. Syscalls arch doesn't have are
// skipped, as libseccomp does; so are rules whose action is the default.
// A syscall from another ABI than arch's (i386, x32, arm32) kills the
// process whatever the default, as libseccomp's bad-arch action: the
// profile's names and numbers are arch's, and a deny-list profile must not
// be bypassed through a compat ABI.
func Compile(s *specs.LinuxSeccomp, arch Arch) (*Filter, error) {
	def, err := action(s.DefaultAction, s.DefaultErrnoRet)
	if err != nil {
		return nil, fmt.Errorf("default action: %w", err)
	}
	flags, err := filterFlags(s.Flags)
	if err != nil {
		return nil, err
	}
	a := &asm{}
	a.emit(bpf.LoadAbsolute{Off: offArch, Size: 4})
	a.jump(bpf.JumpEqual, arch.Audit, "+1", "")
	a.emit(bpf.RetConstant{Val: retKillProcess})
	a.emit(bpf.LoadAbsolute{Off: offNr, Size: 4})
	if arch.x32 != 0 {
		a.jump(bpf.JumpBitsSet, arch.x32, "", "+1")
		a.emit(bpf.RetConstant{Val: retKillProcess})
	}
	for i, r := range s.Syscalls {
		ret, err := action(r.Action, r.ErrnoRet)
		if err != nil {
			return nil, fmt.Errorf("syscalls[%d]: %w", i, err)
		}
		if ret == def {
			continue
		}
		nums := numbers(arch, r.Names)
		for _, nr := range nums {
			if err := a.rule(nr, r.Args, ret); err != nil {
				return nil, fmt.Errorf("syscalls[%d]: %w", i, err)
			}
		}
	}
	a.emit(bpf.RetConstant{Val: def})
	prog, err := a.assemble()
	if err != nil {
		return nil, err
	}
	if len(prog) > maxProgram {
		return nil, fmt.Errorf("the seccomp program has %d instructions, over the kernel's %d", len(prog), maxProgram)
	}
	return &Filter{Program: prog, Flags: flags}, nil
}

func numbers(arch Arch, names []string) []uint32 {
	var nums []uint32
	seen := map[uint32]bool{}
	for _, n := range names {
		if nr, ok := arch.Syscall(n); ok && !seen[nr] {
			seen[nr] = true
			nums = append(nums, nr)
		}
	}
	sort.Slice(nums, func(i, j int) bool { return nums[i] < nums[j] })
	return nums
}

// rule appends one rule: the accumulator holds nr on entry and on exit
// (a rule that loaded arguments reloads it before falling through).
func (a *asm) rule(nr uint32, args []specs.LinuxSeccompArg, ret uint32) error {
	if len(args) == 0 {
		a.jump(bpf.JumpEqual, nr, "", "+1")
		a.emit(bpf.RetConstant{Val: ret})
		return nil
	}
	fail := a.newLabel()
	a.jump(bpf.JumpEqual, nr, "", fail)
	for _, arg := range args {
		if arg.Index > 5 {
			return fmt.Errorf("argument index %d", arg.Index)
		}
		if err := a.compare(arg, fail); err != nil {
			return err
		}
	}
	a.emit(bpf.RetConstant{Val: ret})
	a.label(fail)
	a.emit(bpf.LoadAbsolute{Off: offNr, Size: 4})
	return nil
}

// compare jumps to fail unless the argument matches; it falls through when
// it does.
func (a *asm) compare(arg specs.LinuxSeccompArg, fail string) error {
	lo := uint32(offArgs + 8*arg.Index)
	hi := lo + 4
	v, v2 := arg.Value, arg.ValueTwo
	vhi, vlo := uint32(v>>32), uint32(v)
	pass := a.newLabel()
	switch arg.Op {
	case specs.OpEqualTo:
		a.load(hi)
		a.jump(bpf.JumpEqual, vhi, "", fail)
		a.load(lo)
		a.jump(bpf.JumpEqual, vlo, "", fail)
	case specs.OpNotEqual:
		a.load(hi)
		a.jump(bpf.JumpEqual, vhi, "", pass)
		a.load(lo)
		a.jump(bpf.JumpEqual, vlo, fail, "")
	case specs.OpMaskedEqual: // arg & Value == ValueTwo
		a.load(hi)
		a.emit(bpf.ALUOpConstant{Op: bpf.ALUOpAnd, Val: vhi})
		a.jump(bpf.JumpEqual, uint32(v2>>32), "", fail)
		a.load(lo)
		a.emit(bpf.ALUOpConstant{Op: bpf.ALUOpAnd, Val: vlo})
		a.jump(bpf.JumpEqual, uint32(v2), "", fail)
	case specs.OpGreaterThan, specs.OpGreaterEqual:
		a.load(hi)
		a.jump(bpf.JumpGreaterThan, vhi, pass, "")
		a.jump(bpf.JumpEqual, vhi, "", fail)
		a.load(lo)
		if arg.Op == specs.OpGreaterThan {
			a.jump(bpf.JumpGreaterThan, vlo, "", fail)
		} else {
			a.jump(bpf.JumpGreaterOrEqual, vlo, "", fail)
		}
	case specs.OpLessThan, specs.OpLessEqual:
		a.load(hi)
		a.jump(bpf.JumpGreaterOrEqual, vhi, "", pass) // hi < vhi
		a.jump(bpf.JumpEqual, vhi, "", fail)          // hi > vhi
		a.load(lo)
		if arg.Op == specs.OpLessThan {
			a.jump(bpf.JumpGreaterOrEqual, vlo, fail, "")
		} else {
			a.jump(bpf.JumpGreaterThan, vlo, fail, "")
		}
	default:
		return fmt.Errorf("unknown comparison %q", arg.Op)
	}
	a.label(pass)
	return nil
}

func action(act specs.LinuxSeccompAction, errnoRet *uint) (uint32, error) {
	errno := uint32(errnoEPERM)
	if errnoRet != nil {
		if *errnoRet > 0xffff {
			return 0, fmt.Errorf("errno %d", *errnoRet)
		}
		errno = uint32(*errnoRet)
	}
	switch act {
	case specs.ActKill, specs.ActKillThread:
		return retKillThread, nil
	case specs.ActKillProcess:
		return retKillProcess, nil
	case specs.ActTrap:
		return retTrap, nil
	case specs.ActErrno:
		return retErrno | errno, nil
	case specs.ActTrace:
		return retTrace | errno, nil
	case specs.ActLog:
		return retLog, nil
	case specs.ActAllow:
		return retAllow, nil
	case specs.ActNotify:
		return 0, errors.New("SCMP_ACT_NOTIFY (a seccomp agent) is not supported in a VM")
	}
	return 0, fmt.Errorf("unknown action %q", act)
}

func filterFlags(fs []specs.LinuxSeccompFlag) (uint, error) {
	var f uint
	for _, fl := range fs {
		switch fl {
		case specs.LinuxSeccompFlagLog:
			f |= 2
		case specs.LinuxSeccompFlagSpecAllow:
			f |= 4
		case specs.LinuxSeccompFlagWaitKillableRecv:
			// only for a notify listener, which isn't supported
		default:
			return 0, fmt.Errorf("unknown seccomp flag %q", fl)
		}
	}
	return f, nil
}
