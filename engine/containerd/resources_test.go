package containerd

import (
	"testing"

	specs "github.com/opencontainers/runtime-spec/specs-go"

	saxc "github.com/asc/sax/engine/containers"
)

func TestSpecResources(t *testing.T) {
	limit, pids := int64(64<<20), int64(20)
	devices := []specs.LinuxDeviceCgroup{{Allow: false, Access: "rwm"}}
	opts := specOpts(saxc.CreateSpec{Path: "/bin/sh", Resources: &specs.LinuxResources{
		Memory: &specs.LinuxMemory{Limit: &limit}, Pids: &specs.LinuxPids{Limit: &pids}}})
	s := applySpec(t, opts)
	if s.Linux.Resources == nil || *s.Linux.Resources.Memory.Limit != limit || *s.Linux.Resources.Pids.Limit != pids {
		t.Fatalf("resources = %+v", s.Linux.Resources)
	}
	// device rules already in the spec are kept
	s = applySpec(t, nil)
	s.Linux.Resources = &specs.LinuxResources{Devices: devices}
	if err := withResources(&specs.LinuxResources{Pids: &specs.LinuxPids{Limit: &pids}})(nil, nil, nil, s); err != nil {
		t.Fatal(err)
	}
	if len(s.Linux.Resources.Devices) != 1 || *s.Linux.Resources.Pids.Limit != pids {
		t.Fatalf("merged = %+v", s.Linux.Resources)
	}
	// none: the spec is untouched
	if s := applySpec(t, specOpts(saxc.CreateSpec{Path: "/bin/sh"})); s.Linux.Resources != nil {
		t.Fatalf("no limits = %+v", s.Linux.Resources)
	}
}

func TestSpecCopy(t *testing.T) {
	limit := int64(1 << 20)
	old := applySpec(t, nil)
	old.Linux.Resources = &specs.LinuxResources{Devices: []specs.LinuxDeviceCgroup{{Access: "rwm"}}}
	next := specCopy(old)
	if err := withResources(&specs.LinuxResources{Memory: &specs.LinuxMemory{Limit: &limit}})(nil, nil, nil, next); err != nil {
		t.Fatal(err)
	}
	if old.Linux.Resources.Memory != nil || next.Linux.Resources.Memory == nil || len(next.Linux.Resources.Devices) != 1 {
		t.Fatalf("old = %+v next = %+v", old.Linux.Resources, next.Linux.Resources)
	}
}
