//go:build !windows

package modules

import (
	"os"
	"syscall"
)

// Exec runs the module binary at path in place of this process, with args
// (the sax command line, without the program name). It returns only on
// failure.
func Exec(path string, args []string) error {
	return syscall.Exec(path, append([]string{path}, args...), os.Environ())
}
