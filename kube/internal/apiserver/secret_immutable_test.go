package apiserver

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
)

func TestImmutableSecret(t *testing.T) {
	yes, no := true, false
	old := &corev1.Secret{Immutable: &yes, Data: map[string][]byte{"k": []byte("v")}}
	tests := []struct {
		name string
		new  *corev1.Secret
		old  *corev1.Secret
		errs int
	}{
		{"unchanged", &corev1.Secret{Immutable: &yes, Data: map[string][]byte{"k": []byte("v")}}, old, 0},
		{"data changed", &corev1.Secret{Immutable: &yes, Data: map[string][]byte{"k": []byte("w")}}, old, 1},
		{"made mutable", &corev1.Secret{Immutable: &no, Data: map[string][]byte{"k": []byte("v")}}, old, 1},
		{"unset and changed", &corev1.Secret{Data: map[string][]byte{}}, old, 2},
		{"mutable before", &corev1.Secret{Immutable: &yes, Data: map[string][]byte{"k": []byte("x")}}, &corev1.Secret{}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := immutableSecret(tt.new, tt.old); len(got) != tt.errs {
				t.Errorf("errors %v, want %d", got, tt.errs)
			}
		})
	}
	if immutableSecret(&corev1.Secret{}, nil) != nil {
		t.Error("a create")
	}
}
