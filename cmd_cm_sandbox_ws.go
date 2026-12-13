package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/asc/sax/internal/machine"
)

// workspaceEnv is what decides whether a directory may be a sandbox's
// workspace.
type workspaceEnv struct {
	home      string   // the user's home: too broad to hand an agent
	shared    string   // what the machine shares ("" for everything, as on Linux)
	protected []string // directories holding engine sockets and machine state
}

// currentWorkspaceEnv is this host's: on Linux the engine shares
// everything; machines share home only. ~/.sax and the engine's socket
// directory hold sockets that would let a sandbox drive the engine.
func currentWorkspaceEnv() workspaceEnv {
	home, _ := os.UserHomeDir()
	env := workspaceEnv{home: home}
	if home != "" {
		env.protected = append(env.protected, filepath.Join(home, ".sax"))
	}
	if machine.NativeOnly() {
		sock, bk := machine.NativeSockets()
		env.protected = append(env.protected, filepath.Dir(sock), filepath.Dir(bk))
	} else {
		env.shared = home
	}
	return env
}

// realPath is p absolute with symlinks resolved; a path that does not
// exist stays as given (absolute).
func realPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		return r
	}
	return abs
}

// within reports whether p is base or inside it.
func within(p, base string) bool {
	rel, err := filepath.Rel(base, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// sandboxWorkspace resolves dir (it must exist) and checks it: the
// machine must share it, and unless unsafe it may not be /, home, or a
// directory that contains or lies inside the engine's sockets.
func sandboxWorkspace(dir string, env workspaceEnv, unsafe bool) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("workspace %s: %w", dir, err)
	}
	ws, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("workspace %s: %w", dir, err)
	}
	if !unsafe {
		if err := checkWorkspaceSafe(ws, env); err != nil {
			return "", err
		}
	}
	if env.shared != "" && !within(ws, realPath(env.shared)) {
		return "", fmt.Errorf("workspace %s is outside %s, the only directory the machine shares (use --workspace or --no-workspace)", ws, env.shared)
	}
	return ws, nil
}

func checkWorkspaceSafe(ws string, env workspaceEnv) error {
	const hint = "pick a project directory with --workspace, or --unsafe-workspace"
	if ws == filepath.Dir(ws) {
		return fmt.Errorf("workspace %s is the root directory: %s", ws, hint)
	}
	if env.home != "" && ws == realPath(env.home) {
		return fmt.Errorf("workspace %s is your home directory: %s", ws, hint)
	}
	for _, p := range env.protected {
		rp := realPath(p)
		if within(rp, ws) || within(ws, rp) {
			return fmt.Errorf("workspace %s would expose %s (engine sockets): %s", ws, p, hint)
		}
	}
	return nil
}
