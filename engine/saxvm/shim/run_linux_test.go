//go:build linux

package shim

import (
	"testing"

	bootapi "github.com/containerd/containerd/api/runtime/bootstrap/v1"
	"google.golang.org/protobuf/proto"
)

func TestParseFlags(t *testing.T) {
	f, err := parseFlags([]string{"-namespace", "ns", "-address", "/run/c.sock", "-publish-binary", "/usr/bin/containerd", "-id", "c1", "start"})
	if err != nil || f.namespace != "ns" || f.id != "c1" || f.address != "/run/c.sock" || f.action != "start" {
		t.Fatalf("%+v %v", f, err)
	}
	if f, _ := parseFlags([]string{"-namespace", "ns", "-id", "c1"}); f.action != "" {
		t.Fatalf("serve: %+v", f)
	}
	if _, err := parseFlags([]string{"-nope"}); err == nil {
		t.Fatal("unknown flag accepted")
	}
}

func TestBootstrap(t *testing.T) {
	t.Setenv("TTRPC_ADDRESS", "/run/c.sock.ttrpc")
	f := flags{namespace: "ns", id: "c1", address: "/run/c.sock"}
	modern, _ := proto.Marshal(&bootapi.BootstrapParams{InstanceID: "c1", Namespace: "ns", ContainerdGrpcAddress: "/x"})
	if p, ok := bootstrap(modern, f); !ok || p.ContainerdGrpcAddress != "/x" {
		t.Fatalf("containerd 2.x: %v %v", p, ok)
	}
	other, _ := proto.Marshal(&bootapi.BootstrapParams{InstanceID: "c2", Namespace: "ns"})
	for name, in := range map[string][]byte{"empty": nil, "runtime options": []byte("\x0a\x05junk"), "other id": other} {
		p, ok := bootstrap(in, f)
		if ok || p.InstanceID != "c1" || p.ContainerdGrpcAddress != "/run/c.sock" || p.ContainerdTtrpcAddress != "/run/c.sock.ttrpc" {
			t.Errorf("%s: %v %v", name, p, ok)
		}
	}
}
