package build

import (
	"fmt"
	"strings"
)

// Command is a parsed `sax cm build` command line.
type Command struct {
	Options
	Quiet   bool   // -q: print only the image ID
	IIDFile string // --iidfile: write the image ID here
}

// valueFlags take a value; repeatable ones collect.
var valueFlags = map[string]string{
	"-t": "tag", "--tag": "tag", "-f": "file", "--file": "file", "--build-arg": "build-arg",
	"--label": "label", "--target": "target", "--progress": "progress", "--iidfile": "iidfile",
}

var boolFlags = map[string]string{"--no-cache": "no-cache", "--pull": "pull", "-q": "quiet", "--quiet": "quiet"}

// laterFlags are docker build flags sax does not take yet.
var laterFlags = map[string]bool{
	"--platform": true, "--secret": true, "--ssh": true, "--cache-from": true, "--cache-to": true, "--output": true,
	"-o": true, "--build-context": true, "--network": true, "--load": true, "--push": true, "--add-host": true,
	"--shm-size": true, "--ulimit": true, "--allow": true, "--attest": true, "--sbom": true, "--provenance": true,
	"--metadata-file": true, "--builder": true, "--check": true, "--call": true,
}

// ParseArgs reads docker build's flags (in any order around the context
// path) into a Command. Short flags work as pflag reads them: -t app,
// -tapp, -t=app, and grouped as in -qt app.
func ParseArgs(args []string) (Command, error) {
	c := Command{Options: Options{BuildArgs: map[string]string{}, Labels: map[string]string{}}}
	var paths []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			paths = append(paths, args[i+1:]...)
			i = len(args)
		case !strings.HasPrefix(a, "-") || a == "-":
			paths = append(paths, a)
		case strings.HasPrefix(a, "--"):
			next, err := c.long(a, args[i+1:])
			if err != nil {
				return Command{}, err
			}
			i += next
		default:
			next, err := c.shorts(a, args[i+1:])
			if err != nil {
				return Command{}, err
			}
			i += next
		}
	}
	if len(paths) != 1 {
		return Command{}, fmt.Errorf(`"build" requires exactly 1 argument (the context directory), got %d`, len(paths))
	}
	if paths[0] == "-" {
		return Command{}, fmt.Errorf("a context from stdin is not supported yet: give a directory")
	}
	if c.Dockerfile == "-" {
		return Command{}, fmt.Errorf("a Dockerfile from stdin is not supported yet: give a path")
	}
	c.ContextDir = paths[0]
	if c.Quiet && c.Progress == "" {
		c.Progress = "quiet"
	}
	return c, nil
}

// long reads one --flag[=value]; it returns how many following args it used.
func (c *Command) long(a string, rest []string) (int, error) {
	name, value, hasValue := strings.Cut(a, "=")
	if b, ok := boolFlags[name]; ok {
		on, err := boolValue(name, value, hasValue)
		if err != nil {
			return 0, err
		}
		c.setBool(b, on)
		return 0, nil
	}
	key, ok := valueFlags[name]
	if !ok {
		return 0, unknownFlag(name)
	}
	used := 0
	if !hasValue {
		if len(rest) == 0 {
			return 0, fmt.Errorf("flag needs an argument: %s", name)
		}
		value, used = rest[0], 1
	}
	return used, c.setValue(key, value)
}

// shorts reads -x, -xVALUE, -x=VALUE or a group such as -qt.
func (c *Command) shorts(a string, rest []string) (int, error) {
	for j := 1; j < len(a); j++ {
		name := "-" + a[j:j+1]
		if b, ok := boolFlags[name]; ok {
			c.setBool(b, true)
			continue
		}
		key, ok := valueFlags[name]
		if !ok {
			return 0, unknownFlag(name)
		}
		if value := strings.TrimPrefix(a[j+1:], "="); value != "" {
			return 0, c.setValue(key, value)
		}
		if len(rest) == 0 {
			return 0, fmt.Errorf("flag needs an argument: %s", name)
		}
		return 1, c.setValue(key, rest[0])
	}
	return 0, nil
}

func boolValue(name, value string, hasValue bool) (bool, error) {
	if !hasValue {
		return true, nil
	}
	switch value {
	case "true", "1":
		return true, nil
	case "false", "0":
		return false, nil
	}
	return false, fmt.Errorf("invalid value %q for %s", value, name)
}

func unknownFlag(name string) error {
	if laterFlags[name] {
		return fmt.Errorf("%s is not supported by sax cm build yet", name)
	}
	return fmt.Errorf("unknown flag: %s", name)
}

func (c *Command) setBool(key string, on bool) {
	switch key {
	case "no-cache":
		c.NoCache = on
	case "pull":
		c.Pull = on
	case "quiet":
		c.Quiet = on
	}
}

func (c *Command) setValue(key, value string) error {
	switch key {
	case "tag":
		c.Tags = append(c.Tags, value)
	case "file":
		c.Dockerfile = value
	case "target":
		c.Target = value
	case "iidfile":
		c.IIDFile = value
	case "progress":
		switch value {
		case "auto", "plain", "tty", "quiet", "rawjson":
			c.Progress = value
		default:
			return fmt.Errorf("invalid progress mode %q: use auto, plain, tty, quiet or rawjson", value)
		}
	case "build-arg", "label":
		k, v, ok := strings.Cut(value, "=")
		if k == "" {
			return fmt.Errorf("invalid --%s %q", key, value)
		}
		m := c.BuildArgs
		if key == "label" {
			m = c.Labels
		}
		if !ok && key == "build-arg" { // docker takes the value from the environment
			v, ok = lookupEnv(k)
			if !ok {
				return nil
			}
		}
		m[k] = v
	}
	return nil
}
