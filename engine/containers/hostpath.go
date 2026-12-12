package containers

import (
	"fmt"
	"strings"
)

// hostPath maps a bind mount's source as the client wrote it to a path the
// engine can mount. By default it is the path itself; on WSL (sax cm on
// Windows) the client is Windows and sends C:\... paths.
var hostPath = func(p string) (string, error) { return p, nil }

// windowsClient: binds may start with a drive letter (C:\x:/app).
var windowsClient bool

// SetHostPaths selects how bind sources are read: "" (as given) or "wsl"
// (Windows paths, mapped to WSL's /mnt/<drive>). It returns a function
// restoring the previous mode, for tests.
func SetHostPaths(mode string) (restore func()) {
	oldPath, oldWin := hostPath, windowsClient
	switch mode {
	case "":
		hostPath, windowsClient = func(p string) (string, error) { return p, nil }, false
	default:
		distro, ok := strings.CutPrefix(mode, "wsl")
		if !ok || (distro != "" && distro[0] != ':') {
			panic(fmt.Sprintf("unknown host path mode %q", mode))
		}
		distro = strings.TrimPrefix(distro, ":")
		hostPath = func(p string) (string, error) { return wslHostPath(p, distro) }
		windowsClient = true
	}
	return func() { hostPath, windowsClient = oldPath, oldWin }
}

// ValidHostPaths reports whether mode is one SetHostPaths takes: "",
// "wsl" or "wsl:DISTRO" (the engine's own distro, for \\wsl.localhost
// paths).
func ValidHostPaths(mode string) bool {
	return mode == "" || mode == "wsl" || strings.HasPrefix(mode, "wsl:")
}

// wslHostPath maps C:\x and C:/x to /mnt/c/x, and paths in the engine's
// own distro as Windows names them (\\wsl.localhost\DISTRO\x,
// \\wsl$\DISTRO\x, with either slash) to /x. Anything else is left as it
// is. Another distro's files are not reachable from this one: an error,
// rather than an empty directory mounted in their place.
func wslHostPath(p, distro string) (string, error) {
	if isDrivePath(p) {
		return "/mnt/" + strings.ToLower(p[:1]) + "/" + strings.ReplaceAll(p[3:], `\`, "/"), nil
	}
	s := strings.ReplaceAll(p, `\`, "/")
	for _, prefix := range []string{"//wsl.localhost/", "//wsl$/"} {
		if len(s) <= len(prefix) || !strings.EqualFold(s[:len(prefix)], prefix) {
			continue
		}
		name, rest, _ := strings.Cut(s[len(prefix):], "/")
		if distro == "" || !strings.EqualFold(name, distro) {
			return "", fmt.Errorf("%s is in WSL distro %s: only this machine's files (and Windows drives) can be mounted", p, name)
		}
		return "/" + rest, nil
	}
	return p, nil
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
