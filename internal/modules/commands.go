package modules

import (
	"fmt"
	"io"
	"strings"
)

// Command is one of sax's top-level commands and the module that has it
// ("" for the core).
type Command struct {
	Name    string
	Module  string
	Summary string
	Hidden  bool // a spelling or machinery: known, not listed
}

// Commands are every top-level word sax takes, so the core can tell a typo
// from a command whose module isn't installed. A test checks term's
// commands against main.go.
var Commands = []Command{
	{Name: "update", Summary: "update sax and its modules"},
	{Name: PluginCommand, Summary: "list, install and update modules (short: sxp)"},
	{Name: "help", Summary: "this help (with term installed: every session command)"},
	{Name: "mcp", Module: "term", Summary: "MCP server for AI agents (stdio)"},
	{Name: "nx", Module: "term", Summary: "NX workspace: serve, list and stop apps"},
	{Name: "net", Module: "term", Summary: "virtual networks: run a project's apps behind a router"},
	{Name: "cmm", Module: "term", Summary: "compose on a machine"},
	{Name: "cuc", Module: "term", Summary: "dev container: up, claude, down, status"},
	{Name: "kview", Module: "term", Summary: "a session with a tab per pod of a sax k cluster"},
	{Name: "themes", Module: "term", Summary: "list and set color themes"},
	{Name: "theme", Module: "term", Hidden: true},
	{Name: "completion", Module: "term", Summary: "shell completion script"},
	{Name: "setup", Module: "term", Summary: "set up shell completion"},
	{Name: "__complete", Module: "term", Hidden: true},
	{Name: "cm", Module: "cm", Summary: "machines, image builds, sandboxes (short: sxcm)"},
	{Name: "vm", Module: "vm", Summary: "the saxvm runtime (short: sxvm)"},
	{Name: "k", Module: "k", Summary: "clusters: Kubernetes-compatible, containers and micro-VMs (short: sxk)"},
}

// IsCommand reports whether word is one of sax's top-level commands.
func IsCommand(word string) bool {
	_, ok := lookupCommand(word)
	return ok
}

func lookupCommand(word string) (Command, bool) {
	for _, c := range Commands {
		if c.Name == word {
			return c, true
		}
	}
	return Command{}, false
}

// Suggest is the listed command closest to word, "" when none is close
// enough: a word that starts one, or one at most a typo or two away.
func Suggest(word string) string {
	if len(word) < 2 {
		return ""
	}
	best, bestDist := "", -1
	for _, c := range Commands {
		if c.Hidden {
			continue
		}
		d := editDistance(word, c.Name)
		if strings.HasPrefix(c.Name, word) {
			d = 1
		}
		if d <= maxTypos(word, c.Name) && (bestDist < 0 || d < bestDist) {
			best, bestDist = c.Name, d
		}
	}
	return best
}

// maxTypos is how far word may be from command name and still mean it.
func maxTypos(word, name string) int {
	if len(name) <= 3 || len(word) <= 3 {
		return 1
	}
	return 2
}

// editDistance is the optimal string alignment distance of a and b:
// inserts, deletes, substitutions and swaps of neighbours count one.
func editDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	d := make([][]int, len(ra)+1)
	for i := range d {
		d[i] = make([]int, len(rb)+1)
		d[i][0] = i
	}
	for j := range d[0] {
		d[0][j] = j
	}
	for i := 1; i <= len(ra); i++ {
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			d[i][j] = min(d[i-1][j]+1, d[i][j-1]+1, d[i-1][j-1]+cost)
			if i > 1 && j > 1 && ra[i-1] == rb[j-2] && ra[i-2] == rb[j-1] {
				d[i][j] = min(d[i][j], d[i-2][j-2]+1)
			}
		}
	}
	return d[len(ra)][len(rb)]
}

// Help is the core's help: sax's commands by module, each module marked
// when it isn't installed.
func Help(w io.Writer, installed func(module string) bool) {
	fmt.Fprintln(w, "usage: sax <command> [args...]")
	fmt.Fprintln(w, "       sax [-l | -a NAME | -c NAME | -x NAME CMD...]   sessions (term)")
	fmt.Fprintln(w, "       sax --version, -v")
	group := func(title, module string) {
		fmt.Fprintln(w)
		if module != "" && !installed(module) {
			title += fmt.Sprintf(" (not installed: sxp -i %s)", module)
		}
		fmt.Fprintln(w, title+":")
		for _, c := range Commands {
			if c.Module == module && !c.Hidden {
				fmt.Fprintf(w, "  %-11s %s\n", c.Name, c.Summary)
			}
		}
	}
	group("core", "")
	group("term", "term")
	group("cm", "cm")
	group("vm", "vm")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "sax <command> help shows a command's own help.")
}

// Unknown is what sax says about a word that isn't a command: the closest
// command if one is near, then the help.
func Unknown(w io.Writer, word string, installed func(module string) bool) {
	fmt.Fprintf(w, "sax: unknown command %q", word)
	if s := Suggest(word); s != "" {
		fmt.Fprintf(w, ": did you mean %q?", s)
	}
	fmt.Fprint(w, "\n\n")
	Help(w, installed)
}
