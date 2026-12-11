package cmm

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// RunOptions are docker compose run's flags that sax cmm takes.
type RunOptions struct {
	Service      string
	Cmd          []string // empty: the service's command
	Entrypoint   []string // nil: the service's entrypoint
	Name         string
	Env          []string
	User         string
	WorkingDir   string
	Rm           bool
	Detach       bool
	TTY          bool
	Interactive  bool
	NoDeps       bool
	ServicePorts bool // publish the service's ports (off by default, as compose)
	Width        uint
	Height       uint
	// BeforeAttach runs just before attaching (e.g. a raw terminal), so
	// builds and dependency waits keep a normal terminal; restore undoes it.
	BeforeAttach func() (restore func(), err error)
}

// Run starts a one-off container of a service (its dependencies first,
// unless NoDeps) and, attached, returns the command's exit code.
func (r *Runner) Run(ctx context.Context, o RunOptions, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if _, err := r.Project.GetDisabledService(o.Service); err == nil {
		// run names the service: its profile counts as active, as in compose
		p, err := r.Project.WithServicesEnabled(o.Service)
		if err != nil {
			return 0, err
		}
		sub := *r
		sub.Project = p
		r = &sub
	}
	s, err := r.Project.GetService(o.Service)
	if err != nil {
		return 0, err
	}
	if err := r.ensureNetworks(ctx); err != nil {
		return 0, err
	}
	if err := r.ensureVolumes(ctx); err != nil {
		return 0, err
	}
	if !o.NoDeps {
		if err := r.upDependencies(ctx, s); err != nil {
			return 0, err
		}
		if err := r.waitDependencies(ctx, s); err != nil {
			return 0, err
		}
	}
	only, err := r.Project.WithSelectedServices([]string{s.Name})
	if err != nil {
		return 0, err
	}
	builder := *r
	builder.Project = only
	if err := builder.buildImages(ctx, UpOptions{}); err != nil {
		return 0, err
	}
	imageID, err := r.ensureImage(ctx, s, "")
	if err != nil {
		return 0, err
	}
	opts, err := r.runCreateOptions(ctx, s, o, imageID)
	if err != nil {
		return 0, err
	}
	created, err := r.Engine.ContainerCreate(ctx, opts)
	if err != nil {
		return 0, fmt.Errorf("create %s: %w", opts.Name, err)
	}
	if o.Detach {
		if _, err := r.Engine.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
			return 0, fmt.Errorf("start %s: %w", opts.Name, err)
		}
		fmt.Fprintln(stdout, opts.Name)
		return 0, nil
	}
	code, err := r.runAttached(ctx, created.ID, o, stdin, stdout, stderr)
	if o.Rm {
		if _, rmErr := r.Engine.ContainerRemove(context.WithoutCancel(ctx), created.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true}); rmErr != nil && err == nil {
			err = fmt.Errorf("remove %s: %w", opts.Name, rmErr)
		}
	}
	return code, err
}

// upDependencies brings up what s depends on (not s itself).
func (r *Runner) upDependencies(ctx context.Context, s types.ServiceConfig) error {
	if len(s.DependsOn) == 0 {
		return nil
	}
	deps, err := r.Project.WithSelectedServices(sortedKeys(s.DependsOn))
	if err != nil {
		return err
	}
	sub := *r
	sub.Project = deps
	return sub.upServices(ctx, UpOptions{})
}

func (r *Runner) runCreateOptions(ctx context.Context, s types.ServiceConfig, o RunOptions, imageID string) (client.ContainerCreateOptions, error) {
	if len(o.Cmd) > 0 {
		s.Command = o.Cmd
	}
	if o.Entrypoint != nil {
		s.Entrypoint = o.Entrypoint
	}
	if o.User != "" {
		s.User = o.User
	}
	if o.WorkingDir != "" {
		s.WorkingDir = o.WorkingDir
	}
	if !o.ServicePorts {
		s.Ports = nil
	}
	s.Restart, s.ContainerName = "no", "" // one-offs never restart
	if s.Deploy != nil {                  // keep resources, drop restart policy and replicas
		d := *s.Deploy
		d.RestartPolicy, d.Replicas = nil, nil
		s.Deploy = &d
	}
	opts, err := createOptions(r.Project, s, 1, "", imageID, func(svc string) (string, error) { return r.serviceContainerID(ctx, svc) })
	if err != nil {
		return opts, err
	}
	name := o.Name
	if name == "" {
		suffix := make([]byte, 6)
		_, _ = rand.Read(suffix)
		name = fmt.Sprintf("%s-%s-run-%s", r.Project.Name, s.Name, hex.EncodeToString(suffix))
	}
	opts.Name = name
	cfg := opts.Config
	cfg.Labels[labelOneoff] = "True"
	delete(cfg.Labels, labelNumber)
	cfg.Env = mergeEnv(cfg.Env, o.Env)
	if opts.NetworkingConfig != nil { // no service alias or fixed IP: a one-off takes no traffic
		for _, ep := range opts.NetworkingConfig.EndpointsConfig {
			ep.Aliases, ep.IPAMConfig = nil, nil
		}
	}
	opts.HostConfig.AutoRemove = o.Rm && o.Detach
	cfg.Tty, cfg.OpenStdin, cfg.StdinOnce = o.TTY, o.Interactive, o.Interactive
	cfg.AttachStdin, cfg.AttachStdout, cfg.AttachStderr = o.Interactive && !o.Detach, !o.Detach, !o.Detach
	if o.TTY {
		opts.HostConfig.ConsoleSize = [2]uint{o.Height, o.Width}
	}
	return opts, nil
}

// runAttached attaches before starting, so no output is missed, and
// returns the exit code.
func (r *Runner) runAttached(ctx context.Context, id string, o RunOptions, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if o.BeforeAttach != nil {
		restore, err := o.BeforeAttach()
		if err != nil {
			return 0, err
		}
		defer restore()
	}
	att, err := r.Engine.ContainerAttach(ctx, id, client.ContainerAttachOptions{Stream: true, Stdin: o.Interactive, Stdout: true, Stderr: true})
	if err != nil {
		return 0, fmt.Errorf("attach: %w", err)
	}
	defer att.Close()
	wait := r.Engine.ContainerWait(ctx, id, client.ContainerWaitOptions{Condition: container.WaitConditionNextExit})
	if _, err := r.Engine.ContainerStart(ctx, id, client.ContainerStartOptions{}); err != nil {
		return 0, fmt.Errorf("start: %w", err)
	}
	if o.Interactive && stdin != nil {
		go func() {
			_, _ = io.Copy(att.Conn, stdin)
			_ = att.CloseWrite()
		}()
	}
	done := make(chan error, 1)
	go func() {
		var err error
		if o.TTY {
			_, err = io.Copy(stdout, att.Reader)
		} else {
			_, err = stdcopy.StdCopy(stdout, stderr, att.Reader)
		}
		done <- err
	}()
	select {
	case res := <-wait.Result:
		<-done // the rest of the output
		if res.Error != nil {
			return int(res.StatusCode), fmt.Errorf("wait: %s", res.Error.Message)
		}
		return int(res.StatusCode), nil
	case err := <-wait.Error:
		return 0, fmt.Errorf("wait: %w", err)
	}
}

// mergeEnv overrides base's KEY=VALUE entries with extra's, by key.
func mergeEnv(base, extra []string) []string {
	out := slices.Clone(base)
	for _, kv := range extra {
		key, _, _ := strings.Cut(kv, "=")
		out = slices.DeleteFunc(out, func(e string) bool {
			k, _, _ := strings.Cut(e, "=")
			return k == key
		})
		out = append(out, kv)
	}
	return out
}
