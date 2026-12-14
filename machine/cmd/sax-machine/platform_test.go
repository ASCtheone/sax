//go:build darwin

package main

import "testing"

// Nested virtualization (KVM in the machine, for saxvm) only for the
// container machine, and only where the Mac has it.
func TestWantNested(t *testing.T) {
	tests := []struct {
		name                     string
		nested, cm, docker, have bool
		want                     bool
	}{
		{"container machine", true, true, false, true, true},
		{"docker machine", true, false, true, true, true},
		{"a plain VM", true, false, false, true, false},
		{"turned off", false, true, false, true, false},
		{"Mac without it", true, true, false, false, false},
	}
	for _, tt := range tests {
		o := options{nested: tt.nested, cm: tt.cm, docker: tt.docker}
		if got := wantNested(o, tt.have); got != tt.want {
			t.Errorf("%s: wantNested = %v, want %v", tt.name, got, tt.want)
		}
	}
}
