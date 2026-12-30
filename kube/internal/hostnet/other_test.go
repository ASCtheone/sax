//go:build !linux

package hostnet

import "testing"

func TestNotLinux(t *testing.T) {
	if _, err := New(Config{}); err == nil {
		t.Fatal("a pod network off Linux")
	}
}
