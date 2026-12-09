//go:build darwin

package main

import (
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"

	"golang.org/x/term"
)

const attachUsage = `usage: sax-machine attach -state DIR [-w GUESTDIR] [-- cmd args...]
       no command: interactive login shell (/bin/sh -l)`

// attachMain runs a shell or a command in the VM of a running daemon,
// through its agent socket. The exit code is the guest process's.
func attachMain(args []string) int {
	fs := flag.NewFlagSet("attach", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	state := fs.String("state", "", "daemon run directory")
	dir := fs.String("w", "", "working directory in the guest")
	if err := fs.Parse(args); err != nil || *state == "" {
		fmt.Fprintln(os.Stderr, attachUsage)
		return 2
	}
	sock := filepath.Join(*state, agentSock)
	dial := func() (net.Conn, error) { return net.Dial("unix", sock) }
	if _, err := os.Stat(sock); err != nil {
		fmt.Fprintf(os.Stderr, "%s machine in %s is not running (no %s)\n", logPrefix, *state, agentSock)
		return 1
	}
	argv := fs.Args()
	if len(argv) == 0 {
		return interactiveExec(dial, []string{"/bin/sh", "-l"}, *dir)
	}
	if term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd())) {
		return interactiveExec(dial, argv, *dir)
	}
	code, err := runExec(dial, argv, *dir, os.Stdin, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, logPrefix, err)
		return 1
	}
	return code
}
