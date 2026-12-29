package modules

import (
	"bytes"
	"strings"
	"testing"
)

func TestSuggest(t *testing.T) {
	for _, tc := range []struct{ word, want string }{
		{"pluggin", "plugin"},
		{"plugins", "plugin"},
		{"pluign", "plugin"}, // swapped letters
		{"plug", "plugin"},   // a start
		{"updte", "update"},
		{"upgrade", ""},
		{"mpc", "mcp"},
		{"nxx", "nx"},
		{"cmn", "cmm"}, // as near as cm: the first listed
		{"thems", "themes"},
		{"theme", "themes"},
		{"complet", "completion"},
		{"sxcm", ""},
		{"zzzzzz", ""},
		{"x", ""},
	} {
		if got := Suggest(tc.word); got != tc.want {
			t.Errorf("Suggest(%q) = %q, want %q", tc.word, got, tc.want)
		}
	}
}

func TestIsCommand(t *testing.T) {
	for _, w := range []string{"update", "plugin", "help", "mcp", "theme", "__complete", "cm", "vm", "k"} {
		if !IsCommand(w) {
			t.Errorf("%s isn't a command", w)
		}
	}
	for _, w := range []string{"pluggin", "", "-l", "sxp"} {
		if IsCommand(w) {
			t.Errorf("%q is a command", w)
		}
	}
}

func TestEditDistance(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"", "", 0}, {"a", "", 1}, {"", "ab", 2}, {"plugin", "plugin", 0},
		{"pluggin", "plugin", 1}, {"pluign", "plugin", 1}, {"kitten", "sitting", 3},
	} {
		if got := editDistance(tc.a, tc.b); got != tc.want {
			t.Errorf("editDistance(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestHelpMarksMissingModules(t *testing.T) {
	var b bytes.Buffer
	Help(&b, func(m string) bool { return m == "cm" })
	out := b.String()
	for _, want := range []string{
		"term (not installed: sxp -i term):", "\ncm:\n", "vm (not installed: sxp -i vm):",
		"  plugin ", "  mcp ", "  cm ", "sax <command> help",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("help lacks %q:\n%s", want, out)
		}
	}
	for _, hidden := range []string{"__complete", "  theme "} {
		if strings.Contains(out, hidden) {
			t.Errorf("help lists %q", hidden)
		}
	}
}

func TestUnknown(t *testing.T) {
	var b bytes.Buffer
	Unknown(&b, "pluggin", func(string) bool { return true })
	if out := b.String(); !strings.HasPrefix(out, `sax: unknown command "pluggin": did you mean "plugin"?`) || !strings.Contains(out, "usage: sax") {
		t.Errorf("out = %q", out)
	}
	b.Reset()
	Unknown(&b, "zzzzzz", func(string) bool { return true })
	if out := b.String(); strings.Contains(out, "did you mean") || !strings.HasPrefix(out, `sax: unknown command "zzzzzz"`) {
		t.Errorf("out = %q", out)
	}
}
