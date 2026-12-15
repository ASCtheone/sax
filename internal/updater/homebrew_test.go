package updater

import "testing"

func TestIsHomebrewPath(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{"/opt/homebrew/Cellar/sax/1.3.0/bin/sax", true},
		{"/usr/local/Cellar/sax/1.3.0_1/bin/sax", true},
		{"/home/linuxbrew/.linuxbrew/Cellar/sax/1.3.0/bin/sax", true},
		{"/Users/me/.local/bin/sax", false},
		{"/usr/local/bin/sax", false},
		{"/opt/homebrew/Cellar/sax", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := isHomebrewPath(tc.path); got != tc.want {
			t.Errorf("isHomebrewPath(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}
