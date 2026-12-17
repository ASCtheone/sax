package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/asc/sax/internal/cmm"
)

// Engine is the Docker API a sandbox needs; *client.Client implements it.
type Engine interface {
	cmm.AttachEngine
	ImageInspect(ctx context.Context, id string, o ...client.ImageInspectOption) (client.ImageInspectResult, error)
	ImagePull(ctx context.Context, ref string, o client.ImagePullOptions) (client.ImagePullResponse, error)
	NetworkInspect(ctx context.Context, id string, o client.NetworkInspectOptions) (client.NetworkInspectResult, error)
	NetworkCreate(ctx context.Context, name string, o client.NetworkCreateOptions) (client.NetworkCreateResult, error)
	NetworkRemove(ctx context.Context, id string, o client.NetworkRemoveOptions) (client.NetworkRemoveResult, error)
	ContainerCreate(ctx context.Context, o client.ContainerCreateOptions) (client.ContainerCreateResult, error)
	ContainerInspect(ctx context.Context, id string, o client.ContainerInspectOptions) (client.ContainerInspectResult, error)
	ContainerRemove(ctx context.Context, id string, o client.ContainerRemoveOptions) (client.ContainerRemoveResult, error)
	ContainerList(ctx context.Context, o client.ContainerListOptions) (client.ContainerListResult, error)
}

var _ Engine = (*client.Client)(nil)

// ErrNotSandbox is a container or network of the sandbox's name that sax
// did not make for it.
var ErrNotSandbox = errors.New("not a sax sandbox")

// Run creates the sandbox's network and container and runs it: attached,
// it returns the command's exit code; detached, it prints the name.
func Run(ctx context.Context, e Engine, o Options, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if err := checkOptions(o); err != nil {
		return 0, err
	}
	allow, err := ExpandRules(o.Allow)
	if err != nil {
		return 0, err
	}
	if err := checkFree(ctx, e, o.Name); err != nil {
		return 0, err
	}
	if err := ensureImage(ctx, e, o.Image, stderr); err != nil {
		return 0, err
	}
	if o.Allow, err = withImagePresets(ctx, e, o.Image, allow); err != nil {
		return 0, err
	}
	proxy, err := ensureNetwork(ctx, e, o)
	if err != nil {
		return 0, err
	}
	netName := NetworkName(o.Name)
	var ca CAFiles
	if len(o.Creds) > 0 {
		if ca, err = setCredentials(ctx, e, netName, o.Creds); err != nil {
			removeNetwork(ctx, e, netName)
			return 0, err
		}
	}
	created, err := e.ContainerCreate(ctx, createOptions(o, netName, proxy, ca))
	if err != nil {
		removeNetwork(ctx, e, netName)
		return 0, fmt.Errorf("create sandbox %s: %w", o.Name, err)
	}
	if len(o.HomeFiles) > 0 {
		// without them the sandbox still works: warn and go on
		if err := seedHome(ctx, e, created.ID, o.Image, o.User, o.HomeFiles); err != nil {
			fmt.Fprintf(stderr, "sandbox %s: home files not written: %v\n", o.Name, err)
		}
	}
	if o.Detach {
		if _, err := e.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
			_ = Remove(context.WithoutCancel(ctx), e, o.Name)
			return 0, fmt.Errorf("start sandbox %s: %w", o.Name, err)
		}
		fmt.Fprintln(stdout, o.Name)
		return 0, nil
	}
	code, err := cmm.RunAttached(ctx, e, created.ID,
		cmm.AttachOptions{TTY: o.TTY, Interactive: true, BeforeAttach: o.BeforeAttach}, stdin, stdout, stderr)
	if o.Rm {
		if rmErr := Remove(context.WithoutCancel(ctx), e, o.Name); rmErr != nil && err == nil {
			err = rmErr
		}
	}
	return code, err
}

func checkOptions(o Options) error {
	if err := ValidName(o.Name); err != nil {
		return err
	}
	if o.Image == "" {
		return errors.New("an image is required")
	}
	if o.Rm && o.Detach {
		return errors.New("--rm needs an attached run: remove a detached sandbox with sax cm sandbox rm")
	}
	return nil
}

// checkFree refuses a name a container already has: a stopped sandbox
// is removed with sandbox rm, never silently.
func checkFree(ctx context.Context, e Engine, name string) error {
	c, err := e.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	switch {
	case cerrdefs.IsNotFound(err):
		return nil
	case err != nil:
		return fmt.Errorf("inspect container %s: %w", name, err)
	case c.Container.Config != nil && c.Container.Config.Labels[LabelName] == name:
		return fmt.Errorf("sandbox %s already exists (sax cm sandbox rm %s)", name, name)
	}
	return fmt.Errorf("a container named %s exists: %w", name, ErrNotSandbox)
}

// ensureImage pulls ref when the engine lacks it.
func ensureImage(ctx context.Context, e Engine, ref string, progress io.Writer) error {
	_, err := e.ImageInspect(ctx, ref)
	if err == nil {
		return nil
	}
	if !cerrdefs.IsNotFound(err) {
		return fmt.Errorf("inspect image %s: %w", ref, err)
	}
	fmt.Fprintf(progress, "Pulling %s\n", ref)
	resp, err := e.ImagePull(ctx, ref, client.ImagePullOptions{})
	if err != nil {
		return fmt.Errorf("pull %s: %w", ref, err)
	}
	defer resp.Close()
	for jm, err := range resp.JSONMessages(ctx) {
		if err != nil {
			return fmt.Errorf("pull %s: %w", ref, err)
		}
		if jm.Error != nil {
			return fmt.Errorf("pull %s: %s", ref, jm.Error.Message)
		}
	}
	return nil
}

// ensureNetwork (re)creates the sandbox's network with the current
// allow-list and returns its proxy's address. A leftover network of the
// same sandbox (its container is gone) is replaced.
func ensureNetwork(ctx context.Context, e Engine, o Options) (string, error) {
	name := NetworkName(o.Name)
	old, err := e.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
	switch {
	case err == nil:
		if old.Network.Labels[LabelName] != o.Name {
			return "", fmt.Errorf("network %s exists: %w", name, ErrNotSandbox)
		}
		if _, err := e.NetworkRemove(ctx, name, client.NetworkRemoveOptions{}); err != nil {
			return "", fmt.Errorf("sandbox %s still exists (sax cm sandbox rm %s): %w", o.Name, o.Name, err)
		}
	case !cerrdefs.IsNotFound(err):
		return "", fmt.Errorf("inspect network %s: %w", name, err)
	}
	if _, err := e.NetworkCreate(ctx, name, networkOptions(o)); err != nil {
		return "", fmt.Errorf("create network %s: %w", name, err)
	}
	n, err := e.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
	var proxy string
	if err == nil {
		proxy, err = proxyAddr(n.Network)
	}
	if err != nil {
		removeNetwork(ctx, e, name)
		return "", fmt.Errorf("network %s: %w", name, err)
	}
	return proxy, nil
}

func removeNetwork(ctx context.Context, e Engine, name string) {
	_, _ = e.NetworkRemove(context.WithoutCancel(ctx), name, client.NetworkRemoveOptions{})
}

// Remove deletes a sandbox's container (forcibly) and network; either may
// already be gone. A container or network of that name that sax did not
// make for the sandbox is left alone.
func Remove(ctx context.Context, e Engine, name string) error {
	c, err := e.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	switch {
	case cerrdefs.IsNotFound(err):
	case err != nil:
		return fmt.Errorf("inspect container %s: %w", name, err)
	case c.Container.Config == nil || c.Container.Config.Labels[LabelName] != name:
		return fmt.Errorf("container %s: %w", name, ErrNotSandbox)
	default:
		if _, err := e.ContainerRemove(ctx, c.Container.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true}); err != nil && !cerrdefs.IsNotFound(err) {
			return fmt.Errorf("remove sandbox %s: %w", name, err)
		}
	}
	netName := NetworkName(name)
	n, err := e.NetworkInspect(ctx, netName, client.NetworkInspectOptions{})
	switch {
	case cerrdefs.IsNotFound(err):
		return nil
	case err != nil:
		return fmt.Errorf("inspect network %s: %w", netName, err)
	case n.Network.Labels[LabelName] != name:
		return fmt.Errorf("network %s: %w", netName, ErrNotSandbox)
	}
	if _, err := e.NetworkRemove(ctx, netName, client.NetworkRemoveOptions{}); err != nil && !cerrdefs.IsNotFound(err) {
		return fmt.Errorf("remove sandbox network %s: %w", netName, err)
	}
	return nil
}

// Info is one sandbox as listed.
type Info struct {
	Name, Image, State, Workspace string
}

// List returns the sandboxes' containers.
func List(ctx context.Context, e Engine) ([]Info, error) {
	res, err := e.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: make(client.Filters).Add("label", LabelName)})
	if err != nil {
		return nil, fmt.Errorf("list sandboxes: %w", err)
	}
	out := make([]Info, 0, len(res.Items))
	for _, c := range res.Items {
		out = append(out, Info{Name: c.Labels[LabelName], Image: c.Image, State: stateOf(c), Workspace: c.Labels[LabelWorkspace]})
	}
	return out, nil
}

func stateOf(c container.Summary) string {
	if c.Status != "" {
		return c.Status
	}
	return string(c.State)
}
