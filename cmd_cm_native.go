//go:build !sax_core && !sax_term && !sax_vm

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/asc/sax/internal/machine"
)

// nativeStatus is sax cm machine status --json on Linux.
type nativeStatus struct {
	Name    string            `json:"name"`
	State   string            `json:"state"`
	Native  bool              `json:"native"`
	Sockets map[string]string `json:"sockets"`
	Error   string            `json:"error,omitempty"`
}

// cmNativeMachine is sax cm machine on Linux, where the default machine is
// the sax engine on this host, run by systemd: there is nothing to start,
// stop or delete from sax.
func cmNativeMachine(cmd string, args []string, out io.Writer) int {
	name, rest := splitMachineName(args)
	if !machine.Native(name) {
		return cmFail(errNoMachines(name))
	}
	switch cmd {
	case "status":
		return cmNativeStatus(name, len(rest) > 0 && rest[0] == "--json", out)
	case "ls", "list":
		st := nativeState(name)
		fmt.Fprintf(out, "NAME\tSTATE\n%s\t%s (this host)\n", st.Name, st.State)
		return 0
	case "start", "stop":
		return cmFail(fmt.Errorf("on Linux the engine is a systemd service: sudo systemctl %s sax-engine sax-buildkitd", cmd))
	default:
		return cmFail(fmt.Errorf("%s: no machine VM on Linux; containers run on this host (sax cm machine status)", cmd))
	}
}

func nativeState(name string) nativeStatus {
	engine, buildkit := machine.NativeSockets()
	st := nativeStatus{Name: name, State: "running", Native: true,
		Sockets: map[string]string{"docker": engine, "buildkitd": buildkit}}
	if err := machine.CheckSocket(engine, "sax-engine"); err != nil {
		st.State, st.Error = "stopped", err.Error()
		if !errors.Is(err, machine.ErrNotRunning) {
			st.State = "unreachable"
		}
	} else if err := machine.CheckSocket(buildkit, "sax-buildkitd"); err != nil {
		st.Error = err.Error() // the engine runs; only builds are unavailable
	}
	return st
}

func cmNativeStatus(name string, asJSON bool, out io.Writer) int {
	st := nativeState(name)
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return cmFail(enc.Encode(st))
	}
	fmt.Fprintf(out, "machine %s: %s (the sax engine on this host)\n", name, st.State)
	fmt.Fprintf(out, "  docker     unix://%s\n  buildkitd  unix://%s\n", st.Sockets["docker"], st.Sockets["buildkitd"])
	if st.Error != "" {
		fmt.Fprintln(os.Stderr, "note:", st.Error)
	}
	if st.State != "running" {
		return 1
	}
	return 0
}
