//go:build integration

package containerd

import (
	"context"
	"os"
	"testing"
)

// Runs against a real containerd: SAX_CONTAINERD_ADDRESS, default
// /run/containerd/containerd.sock (needs root). CI: engine.yml.
func TestSystemAgainstContainerd(t *testing.T) {
	addr := os.Getenv("SAX_CONTAINERD_ADDRESS")
	if addr == "" {
		addr = "/run/containerd/containerd.sock"
	}
	b, err := New(addr, "sax-test")
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	si, err := b.System(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if si.ContainerdVersion == "" || si.Namespace != "sax-test" {
		t.Fatalf("system = %+v", si)
	}
}
