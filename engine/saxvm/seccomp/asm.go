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

// assemble resolves the jumps. A jump too far for BPF's 8-bit offsets
// to the shared default return goes through a nearer copy of it instead.
func (a *asm) assemble() ([]bpf.RawInstruction, error) {
	if err := a.relayDefault(); err != nil {
		return nil, err
	}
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

// relayDefault: the jumps to "default" are only the arch checks at the
// start, which can be far from the end; they jump to a return of the
// default placed right after them instead.
func (a *asm) relayDefault() error {
	end, ok := a.labels["default"]
	if !ok {
		return nil
	}
	ret := a.ins[end]
	var first int = -1
	for at, j := range a.jumps {
		if j[0] == "default" || j[1] == "default" {
			if at > first {
				first = at
			}
		}
	}
	if first < 0 || end-first-1 <= 255 {
		return nil
	}
	// after the last check: an always-taken jump over a copy of the return
	at := first + 1
	rest := append([]bpf.Instruction{bpf.Jump{Skip: 1}, ret}, a.ins[at:]...)
	a.ins = append(a.ins[:at:at], rest...)
	shift := func(p int) int {
		if p >= at {
			return p + 2
		}
		return p
	}
	jumps := map[int][2]string{}
	for p, j := range a.jumps {
		jumps[shift(p)] = j
	}
	a.jumps = jumps
	for name, p := range a.labels {
		a.labels[name] = shift(p)
	}
	a.labels["default"] = at + 1
	return nil
}
