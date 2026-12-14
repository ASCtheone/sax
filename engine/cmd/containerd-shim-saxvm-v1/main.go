//go:build linux

// Command containerd-shim-saxvm-v1 is containerd's io.containerd.saxvm.v1
// runtime: each container in its own Cloud Hypervisor VM.
package main

import saxvm "github.com/asc/sax/engine/saxvm/shim"

func main() { saxvm.Run() }
