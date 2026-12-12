package build

import "testing"

func TestPipePath(t *testing.T) {
	for in, want := range map[string]string{
		"npipe:////./pipe/sax-default-buildkitd": `\\.\pipe\sax-default-buildkitd`,
		"unix:///run/buildkit/buildkitd.sock":    "",
		"tcp://127.0.0.1:1234":                   "",
	} {
		if got := pipePath(in); got != want {
			t.Errorf("pipePath(%q) = %q, want %q", in, got, want)
		}
	}
}
