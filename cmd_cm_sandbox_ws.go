//go:build !sax_core && !sax_term && !sax_vm

package main

import (
	"github.com/asc/sax/internal/sandbox"
)

// workspaceEnv is what decides whether a directory may be a sandbox's
// workspace (sandbox.WorkspaceEnv; the check lives there so the MCP
// tools share it).
type workspaceEnv struct {
	home      string   // the user's home: too broad to hand an agent
	shared    string   // what the machine shares ("" for everything, as on Linux)
	protected []string // directories holding engine sockets and machine state
}

func (e workspaceEnv) sandbox() sandbox.WorkspaceEnv {
	return sandbox.WorkspaceEnv{Home: e.home, Shared: e.shared, Protected: e.protected}
}

// currentWorkspaceEnv is this host's (sandbox.CurrentWorkspaceEnv).
func currentWorkspaceEnv() workspaceEnv {
	env := sandbox.CurrentWorkspaceEnv()
	return workspaceEnv{home: env.Home, shared: env.Shared, protected: env.Protected}
}

// realPath is p absolute with symlinks resolved (sandbox.RealPath).
func realPath(p string) string { return sandbox.RealPath(p) }

// sandboxWorkspace resolves dir and checks it (sandbox.Workspace).
func sandboxWorkspace(dir string, env workspaceEnv, unsafe bool) (string, error) {
	return sandbox.Workspace(dir, env.sandbox(), unsafe)
}
