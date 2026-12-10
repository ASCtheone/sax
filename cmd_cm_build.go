package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"

	"github.com/asc/sax/internal/machine"
)

// cmBuild is `sax cm build`: the sax-build helper runs the build against
// the machine's BuildKit, which stores the image where the engine sees it.
func cmBuild(args []string) int {
	name, rest, err := splitBuildMachine(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sax cm build:", err)
		return 2
	}
	m, err := machine.NewManager()
	if err != nil {
		return cmFail(err)
	}
	addr, err := buildkitAddr(m, name)
	if err != nil {
		return cmFail(err)
	}
	exe, _ := os.Executable()
	helper, err := machine.FindBuildHelper(os.Getenv, exe)
	if err != nil {
		return cmFail(err)
	}
	cmd := exec.Command(helper, append([]string{"--addr", addr}, rest...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return runForwarding(cmd)
}

// runForwarding runs the helper in its own process group and passes it
// every interrupt and terminate sax gets: the first cancels the build, a
// second kills it. (Sharing the terminal's group would deliver Ctrl-C
// twice, and the second copy would kill the helper before it cancels.)
func runForwarding(cmd *exec.Cmd) int {
	cmd.SysProcAttr = ownProcessGroup()
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigs)
	if err := cmd.Start(); err != nil {
		return cmFail(err)
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			select {
			case sig := <-sigs:
				_ = cmd.Process.Signal(sig)
			case <-done:
				return
			}
		}
	}()
	if err := cmd.Wait(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return exitStatus(exit)
		}
		return cmFail(err)
	}
	return 0
}

// buildkitAddr is the BuildKit socket of the running machine name.
func buildkitAddr(m *machine.Manager, name string) (string, error) {
	info, err := m.Status(name)
	if err != nil {
		return "", err
	}
	if info.State != machine.Running || info.Status == nil {
		return "", fmt.Errorf("machine %s is not running: start it with sax cm machine start %s", name, name)
	}
	sock, ok := info.Status.Sockets["buildkitd"]
	if !ok {
		return "", fmt.Errorf("machine %s has no BuildKit socket (was it started with containers enabled?)", name)
	}
	return "unix://" + sock, nil
}

// splitBuildMachine takes --machine NAME (or --machine=NAME) out of args;
// the machine defaults to "default".
func splitBuildMachine(args []string) (string, []string, error) {
	name := "default"
	rest := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--machine":
			if i+1 >= len(args) {
				return "", nil, errors.New("--machine needs a name")
			}
			name = args[i+1]
			i++
		case len(a) > 10 && a[:10] == "--machine=":
			name = a[10:]
		default:
			rest = append(rest, a)
		}
	}
	return name, rest, nil
}
