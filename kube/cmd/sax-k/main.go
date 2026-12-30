// Command sax-k is sax's k module: the sax core runs it for sax k … and
// sxk … with the whole sax command line ("k", then the command).
package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"github.com/asc/sax/kube/internal/apiserver"
	"github.com/asc/sax/kube/internal/cli"
)

// Set via ldflags at build time, to the release's version, as the core's.
var (
	version = "dev"
	commit  = "unknown"
	date    = "unknown"
)

// moduleVersionFlag is how the core (sxp) reads a module's version.
const moduleVersionFlag = "--module-version"

func main() {
	args := os.Args[1:]
	if len(args) > 0 {
		switch args[0] {
		case moduleVersionFlag:
			fmt.Println(version)
			return
		case "--version", "-v":
			fmt.Printf("sax-k %s (commit %s, built %s)\n", version, commit, date)
			return
		case "k":
			args = args[1:]
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	host := cli.DefaultHost()
	if dir := os.Getenv(cli.ServiceDirEnv); dir != "" { // in a sax machine
		host = host.InMachine(dir, "")
	}
	os.Exit(cli.Run(ctx, args, cli.Env{
		Build:   apiserver.Build{Version: version, Commit: commit, Date: date},
		Getenv:  os.Getenv,
		DataDir: cli.DefaultDataDir(os.Geteuid(), os.Getenv("HOME")),
		Out:     os.Stdout,
		ErrOut:  os.Stderr,
		In:      os.Stdin,
		Listen:  func(addr string) (net.Listener, error) { return net.Listen("tcp", addr) },
		Host:    host,
		MacHost: runtime.GOOS == "darwin",
	}))
}
