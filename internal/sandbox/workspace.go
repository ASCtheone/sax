package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/asc/sax/internal/machine"
)

// WorkspaceEnv is what decides whether a directory may be a sandbox's
// workspace.
type WorkspaceEnv struct {
	Home      string   // the user's home: too broad to hand an agent
	Shared    string   // what the machine shares ("" for everything, as on Linux)
	Protected []string // directories holding engine sockets and machine state
}

// CurrentWorkspaceEnv is this host's: on Linux the engine shares
// everything; machines share home only. ~/.sax and the engine's socket
// directory hold sockets that would let a sandbox drive the engine.
func CurrentWorkspaceEnv() WorkspaceEnv {
	home, _ := os.UserHomeDir()
	env := WorkspaceEnv{Home: home}
	if home != "" {
		env.Protected = append(env.Protected, filepath.Join(home, ".sax"))
	}
	if machine.NativeOnly() {
		sock, bk := machine.NativeSockets()
		env.Protected = append(env.Protected, filepath.Dir(sock), filepath.Dir(bk))
	} else {
		env.Shared = home
	}
	return env
}

// RealPath is p absolute with symlinks resolved; a path that does not
// exist stays as given (absolute).
func RealPath(p string) string {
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

// Workspace resolves dir (it must exist) and checks it: the machine must
// share it, and unless unsafe it may not be /, home, or a directory that
// contains or lies inside the engine's sockets.
func Workspace(dir string, env WorkspaceEnv, unsafe bool) (string, error) {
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
	if env.Shared != "" && !within(ws, RealPath(env.Shared)) {
		return "", fmt.Errorf("workspace %s is outside %s, the only directory the machine shares (use --workspace or --no-workspace)", ws, env.Shared)
	}
	return ws, nil
}

func checkWorkspaceSafe(ws string, env WorkspaceEnv) error {
	const hint = "pick a project directory with --workspace, or --unsafe-workspace"
	if ws == filepath.Dir(ws) {
		return fmt.Errorf("workspace %s is the root directory: %s", ws, hint)
	}
	if env.Home != "" && ws == RealPath(env.Home) {
		return fmt.Errorf("workspace %s is your home directory: %s", ws, hint)
	}
	for _, p := range env.Protected {
		rp := RealPath(p)
		if within(rp, ws) || within(ws, rp) {
			return fmt.Errorf("workspace %s would expose %s (engine sockets): %s", ws, p, hint)
		}
	}
	return nil
}
