package proto

import "testing"

func TestValidSockPath(t *testing.T) {
	tests := []struct {
		in   string
		want bool
	}{
		{"/run/containerd/containerd.sock", true},
		{"/run/a.sock", true},
		{"/run/", false},
		{"/run", false},
		{"run/a.sock", false},
		{"/etc/passwd", false},
		{"/run/../etc/passwd", false},
		{"/run//a.sock", false},
		{"/runx/a.sock", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := ValidSockPath(tt.in); got != tt.want {
			t.Errorf("ValidSockPath(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}
