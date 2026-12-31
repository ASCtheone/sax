//go:build !sax_core && !sax_term && !sax_vm

package main

import (
	"io"
	"log"
	"testing"

	"github.com/asc/sax/internal/cmmonitor"
)

func TestMonitorCluster(t *testing.T) {
	logger := log.New(io.Discard, "", 0)
	if c := monitorCluster(cmmonitor.Config{Kubeconfig: "off"}, logger); c != nil {
		t.Errorf("off: %v", c)
	}
	if c := monitorCluster(cmmonitor.Config{Kubeconfig: "/etc/example.kubeconfig"}, logger); c == nil {
		t.Error("a kubeconfig: no cluster")
	}
}
