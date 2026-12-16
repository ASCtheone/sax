//go:build !sax_core && !sax_term && !sax_vm

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"text/tabwriter"

	"github.com/asc/sax/internal/machine"
)

const cmContextUsage = `usage: sax cm context [name]    make the docker CLI use machine name (default "default")
       sax cm context ls        docker contexts, the current one marked
       sax cm context rm [name] remove machine name's context
       sax cm context default   switch the docker CLI back to its default context
       sax cm context link [name] [--force]
                                link /var/run/docker.sock to the machine (sudo), for
                                tools that ignore contexts; --force replaces another link

The context is "sax" for the default machine, "sax-<name>" for others. It is
written to the docker CLI's config ($DOCKER_CONFIG or ~/.docker), keeping
the rest of config.json. DOCKER_HOST, when set, still wins over any context.`

func doCMContext(args []string, out io.Writer) int {
	cfgDir, err := machine.DockerConfigDir()
	if err != nil {
		return cmContextFail(err)
	}
	m, err := machine.NewManager()
	if err != nil {
		return cmContextFail(err)
	}
	return runCMContext(m.Root, cfgDir, args, out)
}

// runCMContext is sax cm context with the machines root and docker config
// directory given, for tests.
func runCMContext(machinesRoot, cfgDir string, args []string, out io.Writer) int {
	cmd, rest := "", args
	if len(args) > 0 {
		cmd, rest = args[0], args[1:]
	}
	switch cmd {
	case "ls", "list":
		return cmContextList(cfgDir, out)
	case "rm", "remove":
		name, _ := splitMachineName(rest)
		return cmContextFail(machine.RemoveDockerContext(cfgDir, machine.ContextName(name)))
	case "link":
		return cmContextLink(machinesRoot, rest, out, sudoLink)
	case "default":
		if err := machine.UseDockerContext(cfgDir, ""); err != nil {
			return cmContextFail(err)
		}
		fmt.Fprintln(out, "docker now uses its default context")
		return 0
	case "help", "-h", "--help":
		fmt.Fprintln(out, helpText("cm", cmContextUsage))
		return 0
	}
	name, extra := splitMachineName(args)
	if len(extra) > 0 {
		fmt.Fprintln(os.Stderr, helpText("cm", cmContextUsage))
		return 2
	}
	return cmContextUse(machinesRoot, cfgDir, name, out)
}

// machineDockerSock is machine name's Docker API socket: the host engine's
// on Linux, else in the machine's directory.
func machineDockerSock(machinesRoot, name string) (string, error) {
	if machine.Native(name) {
		sock, _ := machine.NativeSockets()
		return sock, nil
	}
	if machine.NativeOnly() {
		return "", errNoMachines(name)
	}
	if _, err := os.Stat(filepath.Join(machinesRoot, name)); err != nil {
		return "", fmt.Errorf("no machine %q (sax cm machine start %s)", name, name)
	}
	return machine.DockerSocket(filepath.Join(machinesRoot, name), name), nil
}

func cmContextUse(machinesRoot, cfgDir, name string, out io.Writer) int {
	sock, err := machineDockerSock(machinesRoot, name)
	if err != nil {
		return cmContextFail(err)
	}
	desc := "sax machine " + name
	if machine.Native(name) {
		desc = "sax engine on this host"
	}
	ctx := machine.DockerContext{Name: machine.ContextName(name), Description: desc, Host: machine.Endpoint(sock)}
	if err := machine.WriteDockerContext(cfgDir, ctx); err != nil {
		return cmContextFail(err)
	}
	if err := machine.UseDockerContext(cfgDir, ctx.Name); err != nil {
		return cmContextFail(err)
	}
	fmt.Fprintf(out, "docker now uses context %s (%s)\n", ctx.Name, ctx.Host)
	if h := os.Getenv("DOCKER_HOST"); h != "" {
		fmt.Fprintf(out, "note: DOCKER_HOST=%s is set and overrides the context\n", h)
	}
	return 0
}

// systemDockerSock is where tools look when they ignore DOCKER_HOST.
var systemDockerSock = "/var/run/docker.sock"

// sudoLink makes link point at target as root.
func sudoLink(target, link string) error {
	cmd := exec.Command("sudo", "ln", "-sfn", target, link)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

func cmContextLink(machinesRoot string, args []string, out io.Writer, link func(target, link string) error) int {
	force := false
	var rest []string
	for _, a := range args {
		if a == "--force" || a == "-f" {
			force = true
			continue
		}
		rest = append(rest, a)
	}
	name, extra := splitMachineName(rest)
	if len(extra) > 0 {
		fmt.Fprintln(os.Stderr, helpText("cm", cmContextUsage))
		return 2
	}
	sock, err := machineDockerSock(machinesRoot, name)
	if err != nil {
		return cmContextFail(err)
	}
	cur, err := os.Readlink(systemDockerSock)
	switch {
	case err == nil && cur == sock:
		fmt.Fprintf(out, "%s already points at %s\n", systemDockerSock, sock)
		return 0
	case err == nil && !force:
		return cmContextFail(fmt.Errorf("%s points at %s; --force to replace it", systemDockerSock, cur))
	case err != nil && !errors.Is(err, os.ErrNotExist):
		if _, statErr := os.Lstat(systemDockerSock); statErr == nil {
			return cmContextFail(fmt.Errorf("%s exists and is not a link (another engine?); left alone", systemDockerSock))
		}
	}
	fmt.Fprintf(out, "linking %s -> %s (sudo)\n", systemDockerSock, sock)
	if err := link(sock, systemDockerSock); err != nil {
		return cmContextFail(fmt.Errorf("link %s: %w", systemDockerSock, err))
	}
	return 0
}

func cmContextList(cfgDir string, out io.Writer) int {
	list, err := machine.ListDockerContexts(cfgDir)
	if err != nil {
		return cmContextFail(err)
	}
	cur, err := machine.CurrentDockerContext(cfgDir)
	if err != nil {
		return cmContextFail(err)
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tDOCKER ENDPOINT")
	mark := func(n string) string {
		if n == cur || (cur == "" && n == "default") {
			return n + " *"
		}
		return n
	}
	fmt.Fprintf(tw, "%s\t%s\n", mark("default"), "(docker's own)")
	for _, c := range list {
		fmt.Fprintf(tw, "%s\t%s\n", mark(c.Name), c.Host)
	}
	if err := tw.Flush(); err != nil {
		return cmContextFail(err)
	}
	return 0
}

func cmContextFail(err error) int {
	if err == nil {
		return 0
	}
	fmt.Fprintln(os.Stderr, says("cm", "sax cm context: "+err.Error()))
	return 1
}
