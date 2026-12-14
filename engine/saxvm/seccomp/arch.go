// Package seccomp compiles an OCI seccomp profile into a classic BPF
// program for the guest's own architecture, without libseccomp: the guest
// agent is a static Go binary.
package seccomp

// Arch is a guest architecture the compiler knows.
type Arch struct {
	Name  string // SCMP_ARCH_*
	Audit uint32 // AUDIT_ARCH_*, what seccomp_data.arch holds
	// x32 marks syscall numbers of the x32 ABI, which share x86_64's
	// AUDIT_ARCH and are refused like any other foreign ABI
	x32  uint32
	nums map[string]uint32
}

var (
	AMD64 = Arch{Name: "SCMP_ARCH_X86_64", Audit: 0xc000003e, x32: 0x40000000, nums: sysnumAmd64}
	ARM64 = Arch{Name: "SCMP_ARCH_AARCH64", Audit: 0xc00000b7, nums: sysnumArm64}
)

// Syscall is name's number on a, if a has it.
func (a Arch) Syscall(name string) (uint32, bool) {
	n, ok := a.nums[name]
	return n, ok
}
