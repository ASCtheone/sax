package containers

import (
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"

	"github.com/asc/sax/engine/errs"
)

func TestRuntimesResolve(t *testing.T) {
	plain := DefaultRuntimes()
	withKata := DefaultRuntimes()
	if err := withKata.Add("kata", "io.containerd.kata.v2"); err != nil {
		t.Fatal(err)
	}
	withKata.VM = "kata"
	for _, c := range []struct {
		rt         Runtimes
		hc         container.HostConfig
		name, shim string
		bad        string // a substring of the error
	}{
		{rt: plain, name: "runc", shim: "io.containerd.runc.v2"},
		{rt: plain, hc: container.HostConfig{Isolation: "default"}, name: "runc", shim: "io.containerd.runc.v2"},
		{rt: plain, hc: container.HostConfig{Runtime: "runc"}, name: "runc", shim: "io.containerd.runc.v2"},
		{rt: plain, hc: container.HostConfig{Runtime: "nope"}, bad: "unknown or invalid runtime name: nope"},
		{rt: plain, hc: container.HostConfig{Isolation: "vm"}, bad: "no VM runtime"},
		{rt: plain, hc: container.HostConfig{Isolation: "hyperv"}, bad: "Invalid isolation"},
		{rt: withKata, hc: container.HostConfig{Isolation: "vm"}, name: "kata", shim: "io.containerd.kata.v2"},
		{rt: withKata, hc: container.HostConfig{Isolation: "VM"}, name: "kata", shim: "io.containerd.kata.v2"},
		{rt: withKata, hc: container.HostConfig{Runtime: "kata"}, name: "kata", shim: "io.containerd.kata.v2"},
		{rt: withKata, hc: container.HostConfig{Isolation: "vm", Runtime: "kata"}, name: "kata", shim: "io.containerd.kata.v2"},
		{rt: withKata, hc: container.HostConfig{Isolation: "vm", Runtime: "runc"}, bad: "conflicts"},
		// what a VM can't share with the machine
		{rt: withKata, hc: container.HostConfig{Isolation: "vm", NetworkMode: "host"}, bad: "network host"},
		{rt: withKata, hc: container.HostConfig{Isolation: "vm", PidMode: "host"}, bad: "pid host"},
		{rt: withKata, hc: container.HostConfig{Isolation: "vm", Privileged: true}, bad: "privileged"},
	} {
		name, shim, err := c.rt.Resolve(c.hc)
		if c.bad != "" {
			if err == nil || !strings.Contains(err.Error(), c.bad) || errs.Status(err) != 400 {
				t.Errorf("%+v: want 400 %q, got %v", c.hc, c.bad, err)
			}
			continue
		}
		if err != nil || name != c.name || shim != c.shim {
			t.Errorf("%+v = %s %s %v, want %s %s", c.hc, name, shim, err, c.name, c.shim)
		}
	}
}

func TestRuntimesAdd(t *testing.T) {
	r := DefaultRuntimes()
	for _, bad := range [][2]string{{"", "x"}, {"a b", "x"}, {"k", ""}, {"runc", "io.other.v1"}} {
		if err := r.Add(bad[0], bad[1]); err == nil {
			t.Errorf("Add(%q, %q) accepted", bad[0], bad[1])
		}
	}
	if err := r.Add("kata", "io.containerd.kata.v2"); err != nil {
		t.Fatal(err)
	}
	if got := r.List(); len(got) != 2 || got["kata"] != "io.containerd.kata.v2" || got["runc"] != "io.containerd.runc.v2" {
		t.Fatalf("%v", got)
	}
	if r.IsVM("kata") || r.IsVM("runc") {
		t.Fatal("VM before VM is set")
	}
	r.VM = "kata"
	if !r.IsVM("kata") {
		t.Fatal("kata not VM")
	}
}
