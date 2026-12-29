// Package cli is the sax k command line: sax k … or sxk …, run by the sax
// core as the k module's binary, sax-k.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"strings"

	"github.com/asc/sax/kube/internal/apiserver"
)

// ProgEnv is how the core tells a module the way the user typed the
// command: "sxk" or "sax k" (the core's modules.ProgEnv).
const ProgEnv = "SAX_PROG"

const usage = `usage: sax k version              this module's version
       sax k server [--listen ADDR]  run the control plane (default 127.0.0.1:6443)
       sax k agent                   run the node agent (coming in milestone k1)

sax k runs clusters of containers and micro-VMs, with a Kubernetes-
compatible API: kubectl talks to sax k server. It is being built: see
docs/plan/sax-k.md. So far the server answers /version and the health
checks (kubectl --server http://127.0.0.1:6443 version).`

// defaultListen is where the server listens without --listen.
const defaultListen = "127.0.0.1:6443"

// Env is what a run needs from the process.
type Env struct {
	Build  apiserver.Build
	Getenv func(string) string
	Out    io.Writer
	ErrOut io.Writer
	// Listen opens the server's listener; tests use a free port.
	Listen func(addr string) (net.Listener, error)
}

// prog is the command as the user typed it.
func (e Env) prog() string {
	if e.Getenv(ProgEnv) == "sxk" {
		return "sxk"
	}
	return "sax k"
}

// say writes s with "sax k" named the way the user typed it.
func (e Env) say(s string) string {
	if p := e.prog(); p != "sax k" {
		return strings.ReplaceAll(s, "sax k ", p+" ")
	}
	return s
}

// Run runs a sax k command line (args after "k") and returns the exit
// code. ctx ends the server.
func Run(ctx context.Context, args []string, e Env) int {
	if len(args) == 0 {
		fmt.Fprintln(e.ErrOut, e.say(usage))
		return 2
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprintln(e.Out, e.say(usage)+"\n\nsxk is short for sax k.")
		return 0
	case "version", "v":
		fmt.Fprintf(e.Out, "%s %s (Kubernetes API %s.%s)\n", e.prog(), e.Build.Version, apiserver.KubernetesMajor, apiserver.KubernetesMinor)
		return 0
	case "server":
		return e.fail("server", server(ctx, args[1:], e))
	case "agent":
		fmt.Fprintln(e.ErrOut, e.say("sax k agent: the node agent comes in milestone k1 (docs/plan/sax-k.md)"))
		return 1
	}
	fmt.Fprintf(e.ErrOut, "%s: unknown command %q\n%s\n", e.prog(), args[0], e.say(usage))
	return 2
}

// fail reports err for command cmd and returns the exit code.
func (e Env) fail(cmd string, err error) int {
	if err == nil {
		return 0
	}
	var u usageError
	if errors.As(err, &u) {
		fmt.Fprintf(e.ErrOut, "%s %s: %v\n%s\n", e.prog(), cmd, err, e.say(usage))
		return 2
	}
	fmt.Fprintf(e.ErrOut, "%s %s: %v\n", e.prog(), cmd, err)
	return 1
}

type usageError struct{ error }

func server(ctx context.Context, args []string, e Env) error {
	fs := flag.NewFlagSet("server", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	listen := fs.String("listen", defaultListen, "")
	if err := fs.Parse(args); err != nil {
		return usageError{err}
	}
	if fs.NArg() > 0 {
		return usageError{fmt.Errorf("unexpected argument %q", fs.Arg(0))}
	}
	l, err := e.Listen(*listen)
	if err != nil {
		return err
	}
	fmt.Fprintf(e.ErrOut, "sax k server %s: listening on http://%s\n", e.Build.Version, l.Addr())
	return apiserver.Serve(ctx, l, e.Build)
}
