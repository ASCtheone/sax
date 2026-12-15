//go:build windows

package modules

import (
	"errors"
	"os"
	"os/exec"
	"os/signal"
)

// Exec runs the module binary at path with args (the sax command line,
// without the program name) on this console, then exits with its code:
// Windows has no exec. It returns only when the module can't start.
func Exec(path string, args []string) error {
	cmd := exec.Command(path, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	// Ctrl-C reaches every process on the console: the module handles it,
	// and the core waits for its exit code
	signal.Ignore(os.Interrupt)
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		os.Exit(exit.ExitCode())
	}
	if err != nil {
		return err
	}
	os.Exit(0)
	return nil
}
