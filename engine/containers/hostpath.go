package containers

import (
	"fmt"
	"strings"
)

// hostPath maps a bind mount's source as the client wrote it to a path the
// engine can mount. By default it is the path itself; on WSL (sax cm on
// Windows) the client is Windows and sends C:\... paths.
var hostPath = func(p string) string { return p }

// windowsClient: binds may start with a drive letter (C:\x:/app).
var windowsClient bool

// SetHostPaths selects how bind sources are read: "" (as given) or "wsl"
// (Windows paths, mapped to WSL's /mnt/<drive>). It returns a function
// restoring the previous mode, for tests.
func SetHostPaths(mode string) (restore func()) {
	oldPath, oldWin := hostPath, windowsClient
	switch mode {
	case "":
		hostPath, windowsClient = func(p string) string { return p }, false
	case "wsl":
		hostPath, windowsClient = wslHostPath, true
	default:
		panic(fmt.Sprintf("unknown host path mode %q", mode))
	}
	return func() { hostPath, windowsClient = oldPath, oldWin }
}

// ValidHostPaths reports whether mode is one SetHostPaths takes.
func ValidHostPaths(mode string) bool { return mode == "" || mode == "wsl" }

// wslHostPath maps C:\x and C:/x to /mnt/c/x, and paths in a WSL distro
// as Windows names them (\\wsl.localhost\DISTRO\x, \\wsl$\DISTRO\x) to /x.
// Anything else is left as it is.
func wslHostPath(p string) string {
	if isDrivePath(p) {
		return "/mnt/" + strings.ToLower(p[:1]) + "/" + strings.ReplaceAll(p[3:], `\`, "/")
	}
	for _, prefix := range []string{`\\wsl.localhost\`, `\\wsl$\`} {
		if len(p) > len(prefix) && strings.EqualFold(p[:len(prefix)], prefix) {
			rest := p[len(prefix):]
			i := strings.IndexByte(rest, '\\')
			if i < 0 {
				return "/"
			}
			return strings.ReplaceAll(rest[i:], `\`, "/")
		}
	}
	return p
}

// isDrivePath: C:\... or C:/...
func isDrivePath(p string) bool {
	return len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') &&
		(p[0] >= 'a' && p[0] <= 'z' || p[0] >= 'A' && p[0] <= 'Z')
}

// splitBind splits a -v value into SRC, DST and MODE parts; with a
// Windows client the source may hold a drive letter's colon.
func splitBind(spec string) []string {
	if windowsClient && isDrivePath(spec) {
		i := strings.IndexByte(spec[2:], ':')
		if i < 0 {
			return []string{spec}
		}
		return append([]string{spec[:i+2]}, strings.Split(spec[i+3:], ":")...)
	}
	return strings.Split(spec, ":")
}
