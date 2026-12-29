package modules

import "testing"

func TestInvokedAs(t *testing.T) {
	tests := []struct {
		argv0 string
		args  []string
		want  string
	}{
		{"/usr/local/bin/sxcm", []string{"machine", "status"}, "sxcm"},
		{"/opt/sax/sxvm.exe", nil, "sxvm"},
		{"/usr/bin/sxk", []string{"get"}, "sxk"},
		{"sax", []string{"k", "get"}, "sax k"},
		{"sxp", []string{"-i", "cm"}, "sxp"},
		{"/usr/bin/sax", []string{"cm", "machine"}, "sax cm"},
		{"sax", []string{"vm"}, "sax vm"},
		{"sax", []string{"plugin"}, "sax plugin"},
		{"sax", []string{"cmm", "up"}, "sax"},
		{"sax", nil, "sax"},
	}
	for _, tt := range tests {
		if got := InvokedAs(tt.argv0, tt.args); got != tt.want {
			t.Errorf("InvokedAs(%q, %q) = %q, want %q", tt.argv0, tt.args, got, tt.want)
		}
	}
}

func TestSays(t *testing.T) {
	env := func(prog string) func(string) string {
		return envOf(map[string]string{ProgEnv: prog})
	}
	const s = "usage: sax cm machine start\n       sax cmm up (sax cm context)"
	tests := []struct {
		prog, cmd, want string
	}{
		{"sxcm", "cm", "usage: sxcm machine start\n       sax cmm up (sxcm context)"},
		{"sax cm", "cm", s},
		{"", "cm", s},
		{"sxvm", "cm", s}, // another module's short name changes nothing
		{"sxp", PluginCommand, s},
	}
	for _, tt := range tests {
		if got := Says(s, tt.cmd, env(tt.prog)); got != tt.want {
			t.Errorf("Says(prog %q, %q) = %q, want %q", tt.prog, tt.cmd, got, tt.want)
		}
	}
	if got := Says("sax plugin -i cm", PluginCommand, env("sxp")); got != "sxp -i cm" {
		t.Errorf("plugin: %q", got)
	}
}

func TestUsage(t *testing.T) {
	got := Usage("usage: sax cm build", "cm", envOf(map[string]string{ProgEnv: "sxcm"}))
	if want := "usage: sxcm build\n\nsxcm is short for sax cm."; got != want {
		t.Errorf("Usage = %q, want %q", got, want)
	}
	got = Usage("usage: sax cm build", "cm", envOf(nil))
	if want := "usage: sax cm build\n\nsxcm is short for sax cm."; got != want {
		t.Errorf("Usage = %q, want %q", got, want)
	}
	if got := Usage("x", "term", envOf(nil)); got != "x" {
		t.Errorf("no short name: %q", got)
	}
}

func TestExpand(t *testing.T) {
	aliases := map[string]string{"m": "machine", "st": "status"}
	if got := Expand([]string{"m", "st", "x"}, aliases); got[0] != "machine" || got[1] != "st" {
		t.Errorf("Expand = %q (only the first word)", got)
	}
	in := []string{"m"}
	Expand(in, aliases)
	if in[0] != "m" {
		t.Error("Expand changed its argument")
	}
	if got := Expand(nil, aliases); len(got) != 0 {
		t.Errorf("Expand(nil) = %q", got)
	}
}

func TestIsModuleBinary(t *testing.T) {
	for argv0, want := range map[string]bool{
		"/home/u/.sax/modules/v1/bin/sax-cm": true,
		"/opt/sax/sax-term.exe":              true,
		"/usr/bin/sax":                       false,
		"sxcm":                               false,
		"sax-build":                          false,
	} {
		if got := IsModuleBinary(argv0); got != want {
			t.Errorf("IsModuleBinary(%q) = %v", argv0, got)
		}
	}
}
