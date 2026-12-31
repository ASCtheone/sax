package agent

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// A pod's hostname is its name cut to 63 characters, as kubelet's.
func TestHostname(t *testing.T) {
	long := "termination-message-container" + strings.Repeat("a", 30) + "-b12345"
	tests := []struct {
		name, hostname, want string
	}{
		{"short", "", "short"},
		{"p", "set", "set"},
		{long, "", long[:63]},
		{strings.Repeat("a", 62) + "-x", "", strings.Repeat("a", 62)},
		{strings.Repeat("a", 61) + ".-x", "", strings.Repeat("a", 61)},
	}
	for _, tt := range tests {
		p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: tt.name}, Spec: corev1.PodSpec{Hostname: tt.hostname}}
		if got := hostname(p); got != tt.want {
			t.Errorf("hostname(%q) = %q, want %q", tt.name, got, tt.want)
		}
	}
}
