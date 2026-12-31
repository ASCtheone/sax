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
	if err := withKata.SetVM("kata"); err != nil {
		t.Fatal(err)
	}
	if err := withKata.Add("fc", "io.containerd.kata-fc.v2"); err != nil {
		t.Fatal(err)
	}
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
		{rt: plain, hc: container.HostConfig{Isolation: "hyperv"}, bad: "invalid isolation 'hyperv' on linux"},
		{rt: withKata, hc: container.HostConfig{Isolation: "vm"}, name: "kata", shim: "io.containerd.kata.v2"},
		{rt: withKata, hc: container.HostConfig{Isolation: "VM"}, name: "kata", shim: "io.containerd.kata.v2"},
		{rt: withKata, hc: container.HostConfig{Runtime: "kata"}, name: "kata", shim: "io.containerd.kata.v2"},
		{rt: withKata, hc: container.HostConfig{Isolation: "vm", Runtime: "kata"}, name: "kata", shim: "io.containerd.kata.v2"},
		{rt: withKata, hc: container.HostConfig{Isolation: "vm", Runtime: "runc"}, bad: "conflicts"},
		{rt: withKata, hc: container.HostConfig{Isolation: "vm", Runtime: "fc"}, name: "fc", shim: "io.containerd.kata-fc.v2"},
		// every VM runtime gets the restrictions, not only --isolation vm's
		{rt: withKata, hc: container.HostConfig{Runtime: "fc", Privileged: true}, bad: "privileged"},
		{rt: withKata, hc: container.HostConfig{Runtime: "kata", NetworkMode: "host"}, bad: "network host"},
		// joins are a pod's VM's, checked against the target at create
		{rt: withKata, hc: container.HostConfig{Isolation: "vm", NetworkMode: "container:abc"}, name: "kata", shim: "io.containerd.kata.v2"},
		{rt: withKata, hc: container.HostConfig{Isolation: "vm", IpcMode: "container:abc"}, name: "kata", shim: "io.containerd.kata.v2"},
		{rt: withKata, hc: container.HostConfig{Isolation: "vm", IpcMode: "host"}, bad: "ipc host"},
		// runc keeps them all
		{rt: withKata, hc: container.HostConfig{Privileged: true, NetworkMode: "host"}, name: "runc", shim: "io.containerd.runc.v2"},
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
	if err := r.SetVM("runc"); err == nil {
		t.Fatal("runc accepted as the VM runtime")
	}
	if err := r.Add("r2", "io.containerd.runc.v2"); err != nil {
		t.Fatal(err)
	}
	if err := r.SetVM("r2"); err == nil || r.IsVM("r2") {
		t.Fatal("a runc shim under another name accepted as the VM runtime")
	}
	if got := r.List(); len(got) != 3 || got["kata"] != "io.containerd.kata.v2" || got["runc"] != "io.containerd.runc.v2" {
		t.Fatalf("%v", got)
	}
	if !r.IsVM("kata") || r.IsVM("runc") || r.IsVM("") || r.IsVM("nope") {
		t.Fatal("IsVM")
	}
	if !vmShim("io.containerd.saxvm.v1") || vmShim("io.containerd.runc.v2") {
		t.Fatal("saxvm is a VM shim, runc is not")
	}
	if r.VM() != "" {
		t.Fatal("a VM runtime before SetVM")
	}
	if err := r.SetVM("kata"); err != nil || r.VM() != "kata" {
		t.Fatal(err)
	}
}

func TestRuntimesShim(t *testing.T) {
	r := DefaultRuntimes()
	if s, err := r.Shim(""); err != nil || s != "io.containerd.runc.v2" {
		t.Fatalf("old record: %s %v", s, err)
	}
	if s, err := r.Shim("runc"); err != nil || s != "io.containerd.runc.v2" {
		t.Fatalf("runc: %s %v", s, err)
	}
	// a kata container on an engine started without kata: an error, never runc
	if _, err := r.Shim("kata"); err == nil || !strings.Contains(err.Error(), "not available") {
		t.Fatalf("missing runtime: %v", err)
	}
}
