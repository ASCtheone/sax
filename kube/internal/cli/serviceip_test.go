package cli

import (
	"slices"
	"testing"
)

func TestServiceIP(t *testing.T) {
	for cidr, want := range map[string][]string{"10.96.0.0/12": {"10.96.0.1"}, "10.100.5.0/16": {"10.100.0.1"}, "nope": nil} {
		if got := serviceIP(cidr); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", cidr, got, want)
		}
	}
}
