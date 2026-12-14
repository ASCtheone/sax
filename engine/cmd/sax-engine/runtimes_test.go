package main

import (
	"errors"
	"testing"
)

func TestRuntimesFromFlags(t *testing.T) {
	noKata := func(string) (string, error) { return "", errors.New("not found") }
	kata := func(name string) (string, error) {
		if name != kataShim {
			return "", errors.New("not found")
		}
		return "/usr/bin/" + kataShim, nil
	}

	rt, err := runtimes(options{}, noKata)
	if err != nil || rt.VM() != "" || len(rt.List()) != 1 {
		t.Fatalf("plain: %+v %v", rt.List(), err)
	}
	rt, err = runtimes(options{}, kata)
	if err != nil || rt.VM() != "kata" || rt.List()["kata"] != "io.containerd.kata.v2" {
		t.Fatalf("kata installed: %+v %s %v", rt.List(), rt.VM(), err)
	}
	both := func(string) (string, error) { return "/usr/bin/x", nil }
	rt, err = runtimes(options{}, both)
	if err != nil || rt.VM() != "saxvm" || rt.List()["saxvm"] != "io.containerd.saxvm.v1" || !rt.IsVM("kata") {
		t.Fatalf("saxvm and kata installed: %+v %s %v", rt.List(), rt.VM(), err)
	}
	rt, err = runtimes(options{vmRuntime: "kata"}, both)
	if err != nil || rt.VM() != "kata" {
		t.Fatalf("kata picked: %s %v", rt.VM(), err)
	}
	rt, err = runtimes(options{addRuntimes: runtimeFlags{"fc=io.containerd.kata-fc.v2"}, vmRuntime: "fc"}, noKata)
	if err != nil || rt.VM() != "fc" {
		t.Fatalf("explicit: %+v %s %v", rt.List(), rt.VM(), err)
	}
	for _, o := range []options{
		{addRuntimes: runtimeFlags{"nameonly"}},
		{addRuntimes: runtimeFlags{"bad name=x"}},
		{vmRuntime: "missing"},
		{vmRuntime: "runc"},
		{addRuntimes: runtimeFlags{"r2=io.containerd.runc.v2"}, vmRuntime: "r2"},
	} {
		if _, err := runtimes(o, noKata); err == nil {
			t.Errorf("%+v accepted", o)
		}
	}
}
