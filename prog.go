package main

import (
	"os"

	"github.com/asc/sax/internal/modules"
)

// says rewrites "sax CMD" in s the way the user typed the command (sxcm).
func says(cmd, s string) string { return modules.Says(s, cmd, os.Getenv) }

// helpText is command cmd's help, said the way the user typed it.
func helpText(cmd, s string) string { return modules.Usage(s, cmd, os.Getenv) }
