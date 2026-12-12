package machine

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf16"
)

// On Windows a machine is a WSL 2 distro (sax-NAME) imported from
// sax-wsl-ARCH.tar.gz, with containerd, BuildKit and the engine run by
// sax-init wsl. sax.exe itself is the helper (WSLDaemonCommand): it keeps
// the distro running and serves the engine on named pipes.

// WSLDaemonCommand is the hidden sax cm machine subcommand that runs a
// machine's helper on Windows.
const WSLDaemonCommand = "wsl-daemon"

// wslDir is where in the machine's directory WSL keeps the distro's disk.
const wslDir = "wsl"

// unregisterWSL removes a machine's distro, its disk with it (Windows).
var unregisterWSL = func(distro string) error { return nil }

// afterKill cleans up after machine name's helper was killed rather than
// stopped: on Windows its distro keeps running without it, so it is
// terminated (else the next start collides with its daemons).
var afterKill = func(name string) {}

// helperServing: on Windows a machine.json counts only while its pipe
// exists; Windows reuses pids quickly, and a helper killed or lost in a
// reboot leaves machine.json behind.
func helperServing(st *Status) bool {
	if goos != "windows" {
		return true
	}
	sock := st.Sockets["docker"]
	return sock == "" || Serving(sock)
}

// StartTimeout is how long sax cm machine start waits for the helper: on
// Windows a first start imports the distro first.
func StartTimeout() time.Duration {
	if goos == "windows" {
		return wslReadyTimeout + 30*time.Second
	}
	return 60 * time.Second
}

// StopTimeout is how long sax cm machine stop waits before it kills the
// helper: on Windows sax-init gives its daemons stopGrace (20s), then the
// distro is terminated.
func StopTimeout() time.Duration {
	if goos == "windows" {
		return 60 * time.Second
	}
	return 15 * time.Second
}

// wslReadyTimeout: how long the Windows helper waits for sax-init.
const wslReadyTimeout = 3 * time.Minute

// wslInit is sax-init in the distro.
const wslInit = "/usr/local/bin/sax-init"

// wslSockets are the sockets in the distro served as named pipes, by the
// names machine.json lists them under.
var wslSockets = map[string]string{
	"docker":    "/run/sax/engine.sock",
	"buildkitd": "/run/buildkit/buildkitd.sock",
}

// wslImage is the distro tarball's file name in the assets dir.
func wslImage() string { return "sax-wsl-" + runtime.GOARCH + ".tar.gz" }

// WSLDistro is the WSL distro of machine name.
func WSLDistro(name string) string { return "sax-" + name }

// wslPipe is the named pipe serving socket sock of machine name.
func wslPipe(name, sock string) string { return `\\.\pipe\sax-` + name + "-" + sock }

// wslRun is the wsl.exe arguments that run argv (sax-init's) as root in
// distro, without a shell.
func wslRun(distro string, argv ...string) []string {
	return append([]string{"-d", distro, "-u", "root", "--exec", wslInit}, argv...)
}

// Endpoint is the Docker/BuildKit address of a socket machine.json lists:
// a named pipe (Windows) or a Unix socket path.
func Endpoint(sock string) string {
	if strings.HasPrefix(sock, `\\.\pipe\`) {
		return "npipe://" + strings.ReplaceAll(sock, `\`, "/")
	}
	return "unix://" + sock
}

// ShellCommand is the program and arguments that run argv in machine
// name (a login shell when argv is empty).
func ShellCommand(name string, a Assets, dir string, argv []string) (string, []string) {
	if goos != "windows" {
		return a.Helper, append([]string{"attach", "-state", dir, "--"}, argv...)
	}
	args := []string{"-d", WSLDistro(name), "-u", "root"}
	if len(argv) == 0 {
		return "wsl.exe", append(args, "--cd", "~")
	}
	return "wsl.exe", append(append(args, "--exec"), argv...)
}

// wslBuildArgs is the helper's command line on Windows (sax.exe is the
// helper).
func wslBuildArgs(a Assets, dir string) []string {
	return []string{"cm", "machine", WSLDaemonCommand, "-state", dir, "-name", filepath.Base(dir), "-image", a.Image}
}

// parseWSLList reads wsl.exe --list --quiet: UTF-16LE unless WSL_UTF8=1.
func parseWSLList(b []byte) []string {
	s := string(b)
	if len(b) >= 2 && (b[1] == 0 || (b[0] == 0xff && b[1] == 0xfe)) {
		u := make([]uint16, 0, len(b)/2)
		for i := 0; i+1 < len(b); i += 2 {
			u = append(u, uint16(b[i])|uint16(b[i+1])<<8)
		}
		s = string(utf16.Decode(u))
	}
	var out []string
	for _, l := range strings.Split(strings.TrimPrefix(s, "\ufeff"), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// DockerSocket is the Docker API socket of machine name (directory dir):
// a named pipe on Windows, else docker.sock in dir.
func DockerSocket(dir, name string) string {
	if goos == "windows" {
		return wslPipe(name, "docker")
	}
	return filepath.Join(dir, "docker.sock")
}

// Serving reports whether socket sock (a path or a named pipe) exists.
func Serving(sock string) bool {
	if strings.HasPrefix(sock, `\\.\pipe\`) {
		return pipeExists(sock)
	}
	_, err := os.Stat(sock)
	return err == nil
}
