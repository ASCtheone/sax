package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/asc/sax/kube/internal/agent"
	"github.com/asc/sax/kube/internal/pki"
)

// The systemd units init and join install, and what they are.
const (
	serverUnit        = "sax-k-server"
	agentUnit         = "sax-k-agent"
	serverDescription = "sax k control plane"
	agentDescription  = "sax k node agent"
)

// Host is the machine init and join set up: where its configuration and
// units go, and how it runs systemd.
type Host struct {
	// EtcDir keeps the units' arguments (/etc/sax/k); UnitDir the units
	// (/etc/systemd/system), unless PackagedUnitDir has them: the sax-k
	// package's (/usr/lib/systemd/system).
	EtcDir, UnitDir, PackagedUnitDir string
	// Executable is this module's binary, which the units run.
	Executable string
	// Root is whether this runs as root.
	Root func() bool
	// Systemctl runs systemctl; UnitState is a unit's active state.
	Systemctl func(ctx context.Context, args ...string) error
	UnitState func(ctx context.Context, unit string) string
	// NodeIP is the machine's address; Hostname its name.
	NodeIP   func() string
	Hostname func() (string, error)
	// ServiceDir, in a sax machine (no systemd), is where its init takes
	// services from: units go there as {"argv": [...]} instead.
	ServiceDir string
}

// ServiceDirEnv names a sax machine's service directory: sax k join on a
// Mac sets it for the join it runs in the machine.
const ServiceDirEnv = "SAX_K_SERVICE_DIR"

// machineEtcDir is where a sax machine keeps the units' arguments: on
// its data disk, as /etc is not kept.
const machineEtcDir = "/var/lib/sax/k/etc"

// DefaultHost is this machine.
func DefaultHost() *Host {
	exe, _ := os.Executable()
	return &Host{EtcDir: "/etc/sax/k", UnitDir: "/etc/systemd/system", PackagedUnitDir: "/usr/lib/systemd/system", Executable: exe,
		Root: func() bool { return os.Geteuid() == 0 },
		Systemctl: func(ctx context.Context, args ...string) error {
			out, err := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput()
			if err != nil {
				return fmt.Errorf("systemctl %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
			}
			return nil
		},
		UnitState: func(ctx context.Context, unit string) string {
			out, _ := exec.CommandContext(ctx, "systemctl", "is-active", unit).Output()
			return strings.TrimSpace(string(out))
		},
		NodeIP: agent.PrimaryIP, Hostname: os.Hostname}
}

// InMachine makes h a sax machine's, whose init runs the services in dir;
// the units' arguments go in etcDir ("": machineEtcDir).
func (h *Host) InMachine(dir, etcDir string) *Host {
	if etcDir == "" {
		etcDir = machineEtcDir
	}
	c := *h
	c.ServiceDir, c.EtcDir = dir, etcDir
	c.UnitState = func(_ context.Context, unit string) string {
		if fileExists(c.serviceFile(unit)) {
			return "active"
		}
		return "inactive"
	}
	return &c
}

func (h *Host) serviceFile(unit string) string { return filepath.Join(h.ServiceDir, unit+".json") }

func (h *Host) envFile(unit string) string {
	return filepath.Join(h.EtcDir, strings.TrimPrefix(unit, "sax-k-")+".env")
}

func (h *Host) unitFile(unit string) string { return filepath.Join(h.UnitDir, unit+".service") }

// installed is whether unit has been set up here.
func (h *Host) installed(unit string) bool {
	_, err := os.Stat(h.envFile(unit))
	return err == nil
}

// install writes unit, running this binary's command with args, and
// starts it at boot and now.
func (h *Host) install(ctx context.Context, unit, command, description string, args []string) error {
	for _, a := range args {
		if a == "" || strings.ContainsAny(a, " \t\n\"'\\$") {
			return fmt.Errorf("%s: argument %q: no spaces, quotes or $ in the units' arguments", unit, a)
		}
	}
	if strings.ContainsAny(h.Executable, " \t\n\"'\\$") || !filepath.IsAbs(h.Executable) {
		return fmt.Errorf("%s: this binary's path %q: must be absolute, with no spaces or quotes", unit, h.Executable)
	}
	variable := argsVariable(command)
	if err := os.MkdirAll(h.EtcDir, 0o755); err != nil {
		return err
	}
	if err := pki.WriteFile(h.envFile(unit), []byte(fmt.Sprintf("# %s's arguments, written by sax k init or join\n%s=%s\n",
		unit, variable, strings.Join(args, " "))), 0o644); err != nil {
		return err
	}
	if h.ServiceDir != "" {
		b, err := json.Marshal(map[string][]string{"argv": append([]string{h.Executable, "k", command}, args...)})
		if err != nil {
			return err
		}
		if err := os.MkdirAll(h.ServiceDir, 0o700); err != nil {
			return err
		}
		return pki.WriteFile(h.serviceFile(unit), b, 0o600)
	}
	if h.PackagedUnitDir == "" || !fileExists(filepath.Join(h.PackagedUnitDir, unit+".service")) {
		if err := os.MkdirAll(h.UnitDir, 0o755); err != nil {
			return err
		}
		if err := pki.WriteFile(h.unitFile(unit), []byte(h.unitText(command, description)), 0o644); err != nil {
			return err
		}
	}
	if err := h.Systemctl(ctx, "daemon-reload"); err != nil {
		return err
	}
	return h.Systemctl(ctx, "enable", "--now", unit+".service")
}

// unitText is the unit that runs this binary's command with the
// arguments in its env file; the sax-k package ships the same.
func (h *Host) unitText(command, description string) string {
	unit := "sax-k-" + command
	return fmt.Sprintf(`[Unit]
Description=%s
Documentation=https://github.com/ASCtheone/sax
After=network-online.target sax-engine.service
Wants=network-online.target

[Service]
EnvironmentFile=%s
ExecStart=%s k %s $%s
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
`, description, h.envFile(unit), h.Executable, command, argsVariable(command))
}

func argsVariable(command string) string { return "SAX_K_" + strings.ToUpper(command) + "_ARGS" }
