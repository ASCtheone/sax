// Package kctl drives a sax k cluster for the rest of sax: sax cmm --k,
// the MCP k_* tools, the monitor's cluster alerts and sax kview. It runs
// `sax k ...` (the k module's kubectl) instead of linking client-go,
// which would pull the Kubernetes libraries, and the newer Go they need,
// into the core module. It uses only the cluster's public API.
package kctl

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

// coreEnv names the core that ran this module (modules.CoreEnv); it is
// the sax to run sax k with.
const coreEnv = "SAX_CORE"

// maxStderr is how much of a failed command's stderr goes in its error.
const maxStderr = 4 << 10

// Runner runs a sax k command line (the words after "k").
type Runner interface {
	Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error
}

// Exec runs `<Path> k <args>`: the core, which finds the k module.
type Exec struct{ Path string }

// Default is the sax that ran this module ($SAX_CORE), else this binary.
func Default() Exec {
	if core := os.Getenv(coreEnv); core != "" {
		if st, err := os.Stat(core); err == nil && !st.IsDir() {
			return Exec{Path: core}
		}
	}
	exe, err := os.Executable()
	if err != nil {
		exe = "sax"
	}
	return Exec{Path: exe}
}

// Run runs the command and waits for it.
func (e Exec) Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	cmd := exec.CommandContext(ctx, e.Path, append([]string{"k"}, args...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	return cmd.Run()
}

// Target is the cluster to talk to: a kubeconfig and a context in it.
// Empty fields leave sax k to its defaults ($KUBECONFIG, ~/.kube/config,
// then this machine's admin kubeconfig).
type Target struct {
	Kubeconfig string
	Context    string
}

// Flags are the kubectl flags that select the target.
func (t Target) Flags() []string {
	var out []string
	if t.Kubeconfig != "" {
		out = append(out, "--kubeconfig", t.Kubeconfig)
	}
	if t.Context != "" {
		out = append(out, "--context", t.Context)
	}
	return out
}

// Client runs sax k commands against a target.
type Client struct {
	Runner Runner
	Target Target
}

// New is a client of the default sax for target t.
func New(t Target) Client { return Client{Runner: Default(), Target: t} }

// Run runs sax k with the target's flags, stdout to out; a failure
// carries the command's stderr.
func (c Client) Run(ctx context.Context, args []string, stdin io.Reader, out io.Writer) error {
	var errBuf tailBuffer
	full := append(append([]string{}, args...), c.Target.Flags()...)
	err := c.Runner.Run(ctx, full, stdin, out, &errBuf)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if msg := strings.TrimSpace(errBuf.String()); msg != "" {
		return fmt.Errorf("sax k %s: %s", verb(args), msg)
	}
	return fmt.Errorf("sax k %s: %w", verb(args), err)
}

// Output runs sax k and returns its stdout.
func (c Client) Output(ctx context.Context, args ...string) ([]byte, error) {
	var out bytes.Buffer
	err := c.Run(ctx, args, nil, &out)
	return out.Bytes(), err
}

func verb(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}

// Selector picks objects: a namespace (or all of them), and a name or
// label and field selectors.
type Selector struct {
	Namespace     string
	AllNamespaces bool
	Name          string
	Labels        string
	Fields        string
}

// Args are the kubectl arguments for the selector, after the resource.
func (s Selector) Args() []string {
	var out []string
	if s.Name != "" {
		out = append(out, s.Name)
	}
	switch {
	case s.AllNamespaces:
		out = append(out, "--all-namespaces")
	case s.Namespace != "":
		out = append(out, "--namespace", s.Namespace)
	}
	if s.Labels != "" {
		out = append(out, "--selector", s.Labels)
	}
	if s.Fields != "" {
		out = append(out, "--field-selector", s.Fields)
	}
	return out
}

// errNameAndSelector refuses a name with selectors, which kubectl refuses
// too, but less clearly.
var errNameAndSelector = errors.New("give a name or a selector, not both")

func (s Selector) check() error {
	if s.Name != "" && (s.Labels != "" || s.Fields != "" || s.AllNamespaces) {
		return errNameAndSelector
	}
	return nil
}

// Get lists the objects of resource (pods, deploy,svc, ...) the selector
// picks; a name gives one object.
func (c Client) Get(ctx context.Context, resource string, s Selector) ([]Object, error) {
	if err := s.check(); err != nil {
		return nil, err
	}
	b, err := c.Output(ctx, append([]string{"get", resource, "--output", "json"}, s.Args()...)...)
	if err != nil {
		return nil, err
	}
	return decodeObjects(b)
}

// Apply applies a manifest (JSON or YAML, a List or documents).
func (c Client) Apply(ctx context.Context, manifest []byte, namespace string) (string, error) {
	args := []string{"apply", "--filename", "-"}
	if namespace != "" {
		args = append(args, "--namespace", namespace)
	}
	var out bytes.Buffer
	err := c.Run(ctx, args, bytes.NewReader(manifest), &out)
	return out.String(), err
}

// Delete deletes the objects of resources the selector picks; a missing
// one is not an error.
func (c Client) Delete(ctx context.Context, resources string, s Selector, wait bool) (string, error) {
	if err := s.check(); err != nil {
		return "", err
	}
	if s.Name == "" && s.Labels == "" && s.Fields == "" {
		return "", errors.New("delete needs a name or a selector")
	}
	args := append([]string{"delete", resources, "--ignore-not-found", fmt.Sprintf("--wait=%t", wait)}, s.Args()...)
	var out bytes.Buffer
	err := c.Run(ctx, args, nil, &out)
	return out.String(), err
}

// DeleteRefs deletes objects by kind/name in a namespace.
func (c Client) DeleteRefs(ctx context.Context, refs []string, namespace string) (string, error) {
	if len(refs) == 0 {
		return "", nil
	}
	args := append(append([]string{"delete"}, refs...), "--ignore-not-found")
	if namespace != "" {
		args = append(args, "--namespace", namespace)
	}
	var out bytes.Buffer
	err := c.Run(ctx, args, nil, &out)
	return out.String(), err
}

// tailBuffer keeps the last maxStderr bytes written to it.
type tailBuffer struct{ buf []byte }

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.buf = append(b.buf, p...)
	if over := len(b.buf) - maxStderr; over > 0 {
		b.buf = append([]byte(nil), b.buf[over:]...)
	}
	return len(p), nil
}

func (b *tailBuffer) String() string { return string(b.buf) }
