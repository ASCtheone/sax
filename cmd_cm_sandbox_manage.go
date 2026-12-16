//go:build !sax_core && !sax_term && !sax_vm

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/asc/sax/internal/machine"
	"github.com/asc/sax/internal/sandbox"
)

// sandboxLogs is a parsed sax cm sandbox logs.
type sandboxLogs struct {
	machine, name string
	tail          int
	follow        bool
}

func parseSandboxLogs(args []string) (sandboxLogs, error) {
	fs := flag.NewFlagSet("logs", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var l sandboxLogs
	fs.StringVar(&l.machine, "machine", machine.DefaultName, "")
	fs.BoolVar(&l.follow, "f", false, "")
	fs.BoolVar(&l.follow, "follow", false, "")
	fs.IntVar(&l.tail, "tail", 0, "")
	fs.IntVar(&l.tail, "n", 0, "")
	if err := fs.Parse(args); err != nil {
		return l, err
	}
	if fs.NArg() != 1 {
		return l, errors.New("logs needs one sandbox name")
	}
	if l.tail < 0 {
		return l, errors.New("--tail must be 0 (all) or more")
	}
	l.name = fs.Arg(0)
	return l, nil
}

// setFlag is a string flag that remembers it was given (even empty).
type setFlag struct {
	value string
	set   bool
}

func (f *setFlag) String() string     { return f.value }
func (f *setFlag) Set(v string) error { f.value, f.set = v, true; return nil }

// sandboxPolicy is a parsed sax cm sandbox policy.
type sandboxPolicy struct {
	machine, name string
	change        sandbox.PolicyChange
}

// show: no change asked, so print the list.
func (p sandboxPolicy) show() bool {
	return !p.change.Replace && len(p.change.Add) == 0 && len(p.change.Remove) == 0
}

func parseSandboxPolicy(args []string) (sandboxPolicy, error) {
	fs := flag.NewFlagSet("policy", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var p sandboxPolicy
	var add, remove multiFlag
	var set setFlag
	fs.StringVar(&p.machine, "machine", machine.DefaultName, "")
	fs.Var(&add, "add", "")
	fs.Var(&remove, "remove", "")
	fs.Var(&set, "set", "")
	if err := fs.Parse(args); err != nil {
		return p, err
	}
	if fs.NArg() != 1 {
		return p, errors.New("policy needs one sandbox name")
	}
	if set.set && (len(add) > 0 || len(remove) > 0) {
		return p, errors.New("--set replaces the list: don't combine it with --add or --remove")
	}
	p.name = fs.Arg(0)
	p.change = sandbox.PolicyChange{Add: add, Remove: remove}
	if set.set {
		p.change.Replace, p.change.Set = true, []string{set.value}
	}
	return p, nil
}

func cmSandboxLogs(ctx context.Context, args []string, out io.Writer) error {
	l, err := parseSandboxLogs(args)
	if err != nil {
		return usageError{err}
	}
	c, err := cmmConnect(l.machine)
	if err != nil {
		return err
	}
	defer c.Close()
	return sandbox.Logs(ctx, c, l.name, l.tail, l.follow, out)
}

func cmSandboxPolicy(ctx context.Context, args []string, out, errOut io.Writer) error {
	p, err := parseSandboxPolicy(args)
	if err != nil {
		return usageError{err}
	}
	c, err := cmmConnect(p.machine)
	if err != nil {
		return err
	}
	defer c.Close()
	var res sandbox.PolicyResult
	if p.show() {
		res.Allow, err = sandbox.Policy(ctx, c, p.name)
	} else {
		res, err = sandbox.UpdatePolicy(ctx, c, p.name, p.change)
	}
	if err != nil {
		return err
	}
	for _, r := range res.Kept {
		fmt.Fprintln(errOut, says("cm", fmt.Sprintf("sax cm sandbox: %s stays allowed: it has a credential (--cred)", r)))
	}
	rules := res.Allow
	if len(rules) == 0 {
		fmt.Fprintln(out, "(no rules: everything is denied)")
	}
	for _, r := range rules {
		fmt.Fprintln(out, r)
	}
	return nil
}
