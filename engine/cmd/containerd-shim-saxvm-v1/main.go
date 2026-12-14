//go:build linux

// Command containerd-shim-saxvm-v1 is containerd's io.containerd.saxvm.v1
// runtime: each container in its own Cloud Hypervisor VM.
package main

import (
	"context"

	"github.com/containerd/containerd/v2/pkg/shim"

	saxvm "github.com/asc/sax/engine/saxvm/shim"
)

func main() {
	saxvm.Register()
	shim.RunShim(context.Background(), saxvm.Manager{})
}
