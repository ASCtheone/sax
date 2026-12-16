package main

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/asc/sax/internal/modules"
)

// Every top-level word termMain takes must be in modules.Commands, or the
// core calls it a typo.
func TestTermCommandsKnownToCore(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	start := strings.Index(string(src), "func termMain(")
	if start < 0 {
		t.Fatal("no termMain in main.go")
	}
	end := strings.Index(string(src)[start:], "\n}\n")
	if end < 0 {
		t.Fatal("termMain doesn't end")
	}
	body := string(src)[start : start+end]
	words := regexp.MustCompile(`args\[0\] == "([^"]+)"`).FindAllStringSubmatch(body, -1)
	if len(words) < 8 {
		t.Fatalf("found %d commands in termMain: the pattern no longer matches", len(words))
	}
	for _, w := range words {
		if !strings.HasPrefix(w[1], "-") && !modules.IsCommand(w[1]) {
			t.Errorf("termMain takes %q, which modules.Commands doesn't list", w[1])
		}
	}
}

// cm and vm are the words modules.For sends to their modules.
func TestModuleCommandsKnownToCore(t *testing.T) {
	for _, w := range []string{"cm", "vm", "update", modules.PluginCommand} {
		if !modules.IsCommand(w) {
			t.Errorf("%s isn't listed", w)
		}
		if w == "cm" || w == "vm" {
			if got := modules.For([]string{w}); got != w {
				t.Errorf("For(%s) = %s", w, got)
			}
		}
	}
}
