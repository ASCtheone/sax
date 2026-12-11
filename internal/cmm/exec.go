package cmm

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/client"
)

// ExecOptions are docker compose exec's flags that sax cmm takes.
type ExecOptions struct {
	Service     string
	Index       int // replica number, default 1
	Cmd         []string
	TTY         bool
	Interactive bool
	Detach      bool
	User        string
	WorkingDir  string
	Env         []string
	Privileged  bool
	Width       uint // terminal size when TTY
	Height      uint
}

// Exec runs a command in a service's container and returns its exit code.
func (r *Runner) Exec(ctx context.Context, o ExecOptions, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	id, err := r.replica(ctx, o.Service, o.Index)
	if err != nil {
		return 0, err
	}
	if len(o.Cmd) == 0 {
		return 0, errors.New("no command given")
	}
	size := client.ConsoleSize{Height: o.Height, Width: o.Width}
	created, err := r.Engine.ExecCreate(ctx, id, client.ExecCreateOptions{
		Cmd: o.Cmd, TTY: o.TTY, AttachStdin: o.Interactive && !o.Detach, AttachStdout: !o.Detach, AttachStderr: !o.Detach,
		User: o.User, WorkingDir: o.WorkingDir, Env: o.Env, Privileged: o.Privileged, ConsoleSize: size,
	})
	if err != nil {
		return 0, fmt.Errorf("exec in %s: %w", o.Service, err)
	}
	if o.Detach {
		_, err := r.Engine.ExecStart(ctx, created.ID, client.ExecStartOptions{Detach: true})
		return 0, err
	}
	att, err := r.Engine.ExecAttach(ctx, created.ID, client.ExecAttachOptions{TTY: o.TTY, ConsoleSize: size})
	if err != nil {
		return 0, fmt.Errorf("attach exec: %w", err)
	}
	defer att.Close()
	if o.Interactive && stdin != nil {
		go func() {
			_, _ = io.Copy(att.Conn, stdin)
			_ = att.CloseWrite()
		}()
	}
	if o.TTY {
		_, err = io.Copy(stdout, att.Reader)
	} else {
		_, err = stdcopy.StdCopy(stdout, stderr, att.Reader)
	}
	if err != nil && ctx.Err() == nil {
		return 0, fmt.Errorf("exec output: %w", err)
	}
	res, err := r.Engine.ExecInspect(ctx, created.ID, client.ExecInspectOptions{})
	if err != nil {
		return 0, fmt.Errorf("exec status: %w", err)
	}
	return res.ExitCode, nil
}

// replica is the ID of a service's running container number n (1 if 0).
func (r *Runner) replica(ctx context.Context, service string, n int) (string, error) {
	if _, err := r.Project.GetService(service); err != nil {
		return "", err
	}
	if n == 0 {
		n = 1
	}
	cs, err := r.serviceContainers(ctx, service)
	if err != nil {
		return "", err
	}
	for _, c := range cs {
		if number(c) == n {
			if c.State != "running" {
				return "", fmt.Errorf("container %s is not running", displayName(c))
			}
			return c.ID, nil
		}
	}
	return "", fmt.Errorf("service %q is not running", service)
}
