package mcp

import "testing"

func TestDecodeKeys(t *testing.T) {
	for in, want := range map[string]string{
		`ls -la\n`:         "ls -la\r", // Enter is CR, as a keyboard sends it
		"ls\n":             "ls\r",     // a real newline in the text, too
		`a\rb\tc`:          "a\rb\tc",
		`\x03`:             "\x03", // Ctrl-C
		`\x15echo hi\n`:    "\x15echo hi\r",
		`\e[A`:             "\x1b[A", // Up
		`printf 'a\\nb'\n`: "printf 'a\\nb'\r",
		`trailing\`:        `trailing\`,
		`\xZZ and \q kept`: `\xZZ and \q kept`,
		`\x1`:              `\x1`,
		"tab\there":        "tab\there",
	} {
		if got := decodeKeys(in); got != want {
			t.Errorf("decodeKeys(%q) = %q, want %q", in, got, want)
		}
	}
}
