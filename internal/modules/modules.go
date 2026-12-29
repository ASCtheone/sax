// Package modules is sax's module system: a small core binary (sax) runs
// the module that owns a command (term, cm, vm), built in or as the
// sax-<module> binary next to it or under ~/.sax/modules.
package modules

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Module is one installable part of sax.
type Module struct {
	Name    string
	Summary string
	Short   string // its own command name, "" for none
}

// All is every module, in display order.
var All = []Module{
	{Name: "term", Summary: "terminal: sessions, sax mcp, nx, cuc, sax net, sax cmm"},
	{Name: "cm", Summary: "containers: sax cm (machines, build, sandboxes)", Short: "sxcm"},
	{Name: "vm", Summary: "saxvm: the micro-VM runtime sandboxes run on", Short: "sxvm"},
	{Name: "k", Summary: "clusters: sax k, Kubernetes-compatible, containers and micro-VMs", Short: "sxk"},
}

// Known reports whether name is a module.
func Known(name string) bool {
	for _, m := range All {
		if m.Name == name {
			return true
		}
	}
	return false
}

// CoreEnv names the core binary that runs a module, for the module to
// record or relaunch instead of its own versioned path.
const CoreEnv = "SAX_CORE"

// UpdatedEnv carries, into the core an update re-executes, the version it
// replaced: one update per run, never a loop.
const UpdatedEnv = "SAX_UPDATED_FROM"

// PluginCommand is the core's own command; sxp is its short name.
const PluginCommand = "plugin"

// shortNames maps a program name to the command it stands for.
var shortNames = map[string]string{
	"sxp":  PluginCommand,
	"sxcm": "cm",
	"sxvm": "vm",
	"sxk":  "k",
}

// Alias turns a run under a short name (sxcm, sxvm, sxp) into the sax
// command it stands for: `sxcm machine start` is `sax cm machine start`.
// prog is os.Args[0].
func Alias(prog string, args []string) []string {
	base := strings.TrimSuffix(filepath.Base(prog), ".exe")
	cmd, ok := shortNames[base]
	if !ok {
		return args
	}
	return append([]string{cmd}, args...)
}

// For is the module that owns the command in args: cm and vm by their
// first word (and k), everything else (sessions, mcp, nx, cmm, ...) is term's.
func For(args []string) string {
	if len(args) > 0 {
		switch args[0] {
		case "cm":
			return "cm"
		case "vm":
			return "vm"
		case "k":
			return "k"
		}
	}
	return "term"
}

// BinaryName is module name's executable: sax-<name>, .exe on Windows.
func BinaryName(name string) string {
	if runtime.GOOS == "windows" {
		return "sax-" + name + ".exe"
	}
	return "sax-" + name
}

// modulesRoot is ~/.sax/modules, which holds one directory per version.
func modulesRoot(home string) string {
	return filepath.Join(home, ".sax", "modules")
}

// Home is the user's home directory: $HOME, else the OS's idea of it; ""
// if there is none.
func Home(getenv func(string) string) string {
	if home := getenv("HOME"); home != "" {
		return home
	}
	if home, err := os.UserHomeDir(); err == nil {
		return home
	}
	return ""
}

// Dir is where sxp installs the modules of one core version, laid out
// like a package's prefix (bin/sax-cm, libexec/sax/..., share/sax/...):
// ~/.sax/modules/<version>.
func Dir(home, version string) string {
	return filepath.Join(modulesRoot(home), version)
}

// Find locates module name's binary for a core of version running as exe:
// $SAX_MODULES, then ~/.sax/modules/<version>/bin (what sxp installs), then
// the package's libexec/sax, then next to exe. exe may be "" (unknown).
func Find(name, version, exe string, getenv func(string) string) (string, bool) {
	bin := BinaryName(name)
	var dirs []string
	if d := getenv("SAX_MODULES"); d != "" {
		dirs = append(dirs, d)
	}
	if home := Home(getenv); home != "" {
		dirs = append(dirs, filepath.Join(Dir(home, version), "bin"))
	}
	if exe != "" {
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		dir := filepath.Dir(exe)
		dirs = append(dirs, filepath.Join(dir, "..", "libexec", "sax"), dir)
	}
	for _, d := range dirs {
		p := filepath.Join(d, bin)
		if isExecutable(p) {
			return p, true
		}
	}
	return "", false
}

// isExecutable reports whether p is a file this OS can run.
func isExecutable(p string) bool {
	st, err := os.Stat(p)
	if err != nil || st.IsDir() {
		return false
	}
	return runtime.GOOS == "windows" || st.Mode()&0o111 != 0
}

// IsSelf reports whether the module binary at path is the running binary
// exe, or exe is itself named as module name's binary: running it would
// only run this binary again, forever.
func IsSelf(path, exe, name string) bool {
	if exe == "" {
		return false
	}
	if strings.EqualFold(filepath.Base(exe), BinaryName(name)) {
		return true
	}
	a, err1 := os.Stat(path)
	b, err2 := os.Stat(exe)
	return err1 == nil && err2 == nil && os.SameFile(a, b)
}
