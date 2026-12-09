package api

import "testing"

func TestSplitVersion(t *testing.T) {
	tests := []struct {
		path, wantVer, wantRest string
	}{
		{"/_ping", "", "/_ping"},
		{"/v1.44/version", "1.44", "/version"},
		{"/v1.57/containers/json", "1.57", "/containers/json"},
		{"/v1.5/info", "1.5", "/info"},
		{"/version", "", "/version"},
		{"/v1/info", "", "/v1/info"},
		{"/vx.y/info", "", "/vx.y/info"},
		{"/v1.44", "1.44", "/"},
	}
	for _, tt := range tests {
		v, rest := splitVersion(tt.path)
		if v != tt.wantVer || rest != tt.wantRest {
			t.Errorf("splitVersion(%q) = %q %q, want %q %q", tt.path, v, rest, tt.wantVer, tt.wantRest)
		}
	}
}

func TestCompareVersions(t *testing.T) {
	tests := []struct {
		a, b string
		want int
	}{
		{"1.44", "1.44", 0},
		{"1.9", "1.44", -1},
		{"1.57", "1.44", 1},
		{"2.0", "1.99", 1},
		{"1.44", "1.44.1", -1},
	}
	for _, tt := range tests {
		if got := compareVersions(tt.a, tt.b); got != tt.want {
			t.Errorf("compareVersions(%q, %q) = %d, want %d", tt.a, tt.b, got, tt.want)
		}
	}
}
