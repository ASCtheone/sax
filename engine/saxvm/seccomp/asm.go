package seccomp

import (
	"fmt"
	"strconv"

	"golang.org/x/net/bpf"
)

// asm builds a program with symbolic forward jumps: "" is the next
// instruction, "+1" skips one, anything else is a label.
type asm struct {
	ins    []bpf.Instruction
	jumps  map[int][2]string
	labels map[string]int
	n      int
}

func (a *asm) emit(i bpf.Instruction) { a.ins = append(a.ins, i) }

func (a *asm) load(off uint32) { a.emit(bpf.LoadAbsolute{Off: off, Size: 4}) }

func (a *asm) jump(cond bpf.JumpTest, val uint32, t, f string) {
	if a.jumps == nil {
		a.jumps = map[int][2]string{}
	}
	a.jumps[len(a.ins)] = [2]string{t, f}
	a.emit(bpf.JumpIf{Cond: cond, Val: val})
}

func (a *asm) newLabel() string {
	a.n++
	return "L" + strconv.Itoa(a.n)
}

func (a *asm) label(name string) {
	if a.labels == nil {
		a.labels = map[string]int{}
	}
	a.labels[name] = len(a.ins)
}

func (a *asm) target(at int, to string) (uint8, error) {
	switch {
	case to == "":
		return 0, nil
	case to[0] == '+':
		n, err := strconv.Atoi(to[1:])
		return uint8(n), err
	}
	pos, ok := a.labels[to]
	if !ok {
		return 0, fmt.Errorf("seccomp: no label %s", to)
	}
	d := pos - at - 1
	if d < 0 || d > 255 {
		return 0, fmt.Errorf("seccomp: jump of %d from %d to %s", d, at, to)
	}
	return uint8(d), nil
}

// assemble resolves the jumps. All of them are short (within one rule),
// which BPF's 8-bit offsets need.
func (a *asm) assemble() ([]bpf.RawInstruction, error) {
	for at, j := range a.jumps {
		ji := a.ins[at].(bpf.JumpIf)
		var err error
		if ji.SkipTrue, err = a.target(at, j[0]); err != nil {
			return nil, err
		}
		if ji.SkipFalse, err = a.target(at, j[1]); err != nil {
			return nil, err
		}
		a.ins[at] = ji
	}
	return bpf.Assemble(a.ins)
}
