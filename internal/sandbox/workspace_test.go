package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asc/sax/internal/machine"
)

func TestWorkspace(t *testing.T) {
	home := RealPath(t.TempDir())
	project := filepath.Join(home, "code", "proj")
	if err := os.MkdirAll(filepath.Join(home, ".sax", "machines"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := RealPath(t.TempDir())
	mac := WorkspaceEnv{Home: home, Shared: home, Protected: []string{filepath.Join(home, ".sax")}}
	linux := WorkspaceEnv{Home: home, Protected: mac.Protected}
	cases := []struct {
		name, dir string
		env       WorkspaceEnv
		unsafe    bool
		errPart   string
	}{
		{name: "project", dir: project, env: mac},
		{name: "home", dir: home, env: mac, errPart: "home directory"},
		{name: "home unsafe", dir: home, env: mac, unsafe: true},
		{name: "root", dir: "/", env: linux, errPart: "root directory"},
		{name: "sockets", dir: filepath.Join(home, ".sax", "machines"), env: mac, errPart: "engine sockets"},
		{name: "outside share", dir: outside, env: mac, errPart: "outside"},
		{name: "outside on linux", dir: outside, env: linux},
		{name: "missing", dir: filepath.Join(home, "nope"), env: mac, errPart: "nope"},
	}
	for _, c := range cases {
		ws, err := Workspace(c.dir, c.env, c.unsafe)
		if c.errPart != "" {
			if err == nil || !strings.Contains(err.Error(), c.errPart) {
				t.Errorf("%s: err = %v, want %q", c.name, err, c.errPart)
			}
			continue
		}
		if err != nil || ws != RealPath(c.dir) {
			t.Errorf("%s: %q %v", c.name, ws, err)
		}
	}
}

func TestCurrentWorkspaceEnv(t *testing.T) {
	defer machine.OverrideOS("darwin")()
	mac := CurrentWorkspaceEnv()
	if mac.Home == "" || mac.Shared != mac.Home || len(mac.Protected) != 1 {
		t.Errorf("mac = %+v", mac)
	}
	machine.OverrideOS("linux")
	if linux := CurrentWorkspaceEnv(); linux.Shared != "" || len(linux.Protected) != 3 {
		t.Errorf("linux = %+v", linux)
	}
	if RealPath("relative") == "relative" {
		t.Error("RealPath leaves paths relative")
	}
}
