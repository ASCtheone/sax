package modules

import (
	"path/filepath"
	"regexp"
	"strings"
)

// ProgEnv carries, from the core to the module it runs, how the user typed
// the command: "sxcm" or "sax cm". Help and errors then name it that way.
const ProgEnv = "SAX_PROG"

// InvokedAs is how the user typed the command: a short name (sxcm, sxvm,
// sxp), else "sax cm", "sax vm" or "sax plugin", else "sax".
func InvokedAs(argv0 string, args []string) string {
	base := strings.TrimSuffix(filepath.Base(argv0), ".exe")
	if _, ok := shortNames[base]; ok {
		return base
	}
	if len(args) > 0 {
		for _, cmd := range shortNames {
			if args[0] == cmd {
				return "sax " + cmd
			}
		}
	}
	return "sax"
}

// IsModuleBinary reports whether argv0 is a module's binary (sax-cm, ...),
// which the core runs, rather than the core itself.
func IsModuleBinary(argv0 string) bool {
	base := strings.TrimSuffix(filepath.Base(argv0), ".exe")
	for _, m := range All {
		if base == "sax-"+m.Name {
			return true
		}
	}
	return false
}

// shortName is the short name of sax's command cmd ("cm" -> "sxcm"), or "".
func shortName(cmd string) string {
	for short, c := range shortNames {
		if c == cmd {
			return short
		}
	}
	return ""
}

// Says rewrites "sax CMD" in s the way the user typed the command: as
// "sxcm" when they ran sxcm. ("sax cmm" is another command: it stays.)
func Says(s, cmd string, getenv func(string) string) string {
	prog := getenv(ProgEnv)
	if prog == "" || shortNames[prog] != cmd {
		return s
	}
	re := regexp.MustCompile(`sax ` + regexp.QuoteMeta(cmd) + `\b`)
	return re.ReplaceAllLiteralString(s, prog)
}

// Usage is a command's help, said the way the user typed it, with its
// short name.
func Usage(s, cmd string, getenv func(string) string) string {
	s = Says(s, cmd, getenv)
	if short := shortName(cmd); short != "" {
		s += "\n\n" + short + " is short for sax " + cmd + "."
	}
	return s
}

// Expand replaces args' first word by what it is short for in aliases
// ("m" -> "machine"), in a copy.
func Expand(args []string, aliases map[string]string) []string {
	out := append([]string(nil), args...)
	if len(out) > 0 {
		if full, ok := aliases[out[0]]; ok {
			out[0] = full
		}
	}
	return out
}
