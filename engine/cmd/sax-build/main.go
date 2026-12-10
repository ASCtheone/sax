// Command sax-build runs `sax cm build`: a Dockerfile build on the
// machine's BuildKit, straight into the engine's image store.
//
//	sax-build --addr unix:///path/buildkitd.sock [docker build flags] PATH
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/asc/sax/engine/build"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// exitUsage is docker's status for a command line it cannot run.
const exitUsage = 125

func run(args []string, stdout, stderr io.Writer) int {
	addr, rest := splitAddr(args)
	if addr == "" {
		fmt.Fprintln(stderr, "sax-build: --addr unix:///…/buildkitd.sock is required")
		return exitUsage
	}
	cmd, err := build.ParseArgs(rest)
	if err != nil {
		fmt.Fprintln(stderr, "ERROR:", err)
		return exitUsage
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() { // the first signal cancels the build; a second one kills
		<-ctx.Done()
		stop()
	}()
	res, err := build.Run(ctx, addr, cmd.Options, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "ERROR: failed to build:", err)
		return 1
	}
	return finish(cmd, res, stdout, stderr)
}

// finish reports a finished build: warnings, -q and --iidfile.
func finish(cmd build.Command, res build.Result, stdout, stderr io.Writer) int {
	if n := len(res.Warnings); n > 0 && !cmd.Quiet {
		fmt.Fprintf(stderr, "\n %d warning%s found:\n", n, map[bool]string{true: "s"}[n > 1])
		for _, w := range res.Warnings {
			fmt.Fprintln(stderr, " -", w)
		}
	}
	if cmd.IIDFile != "" {
		if err := os.WriteFile(cmd.IIDFile, []byte(res.ImageID), 0o644); err != nil {
			fmt.Fprintln(stderr, "ERROR: write iidfile:", err)
			return 1
		}
	}
	if cmd.Quiet {
		fmt.Fprintln(stdout, res.ImageID)
	}
	return 0
}

// splitAddr takes --addr VALUE or --addr=VALUE out of args.
func splitAddr(args []string) (string, []string) {
	var addr string
	rest := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--addr" && i+1 < len(args):
			addr = args[i+1]
			i++
		case len(a) > 7 && a[:7] == "--addr=":
			addr = a[7:]
		default:
			rest = append(rest, a)
		}
	}
	return addr, rest
}
