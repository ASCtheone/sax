// Package containerd is the engine backend on a containerd daemon.
package containerd

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/containerd/containerd/v2/client"
	"github.com/containerd/containerd/v2/pkg/namespaces"
	"github.com/containerd/errdefs"

	"github.com/asc/sax/engine/api"
)

// Backend talks to containerd in one namespace.
type Backend struct {
	client    *client.Client
	address   string
	namespace string
}

// New connects to containerd at address; objects live in namespace.
func New(address, namespace string) (*Backend, error) {
	c, err := client.New(address, client.WithDefaultNamespace(namespace), client.WithTimeout(10*time.Second))
	if err != nil {
		return nil, fmt.Errorf("connect containerd %s: %w", address, err)
	}
	return &Backend{client: c, address: address, namespace: namespace}, nil
}

// Close releases the containerd connection.
func (b *Backend) Close() error { return b.client.Close() }

// System implements api.Backend.
func (b *Backend) System(ctx context.Context) (api.SystemInfo, error) {
	ctx = namespaces.WithNamespace(ctx, b.namespace)
	v, err := b.client.Version(ctx)
	if err != nil {
		return api.SystemInfo{}, fmt.Errorf("containerd version: %w", err)
	}
	si := api.SystemInfo{ContainerdVersion: v.Version, ContainerdRevision: v.Revision,
		ContainerdAddress: b.address, Namespace: b.namespace}
	if err := b.countContainers(ctx, &si); err != nil {
		return api.SystemInfo{}, err
	}
	imgs, err := b.client.ImageService().List(ctx)
	if err != nil {
		return api.SystemInfo{}, fmt.Errorf("list images: %w", err)
	}
	si.Images = len(imgs)
	si.SecurityOptions = SecurityOptions()
	return si, nil
}

func (b *Backend) countContainers(ctx context.Context, si *api.SystemInfo) error {
	cs, err := b.client.Containers(ctx)
	if err != nil {
		return fmt.Errorf("list containers: %w", err)
	}
	si.Containers = len(cs)
	for _, c := range cs {
		task, err := c.Task(ctx, nil)
		if errors.Is(err, errdefs.ErrNotFound) {
			si.Stopped++
			continue
		}
		if err != nil {
			return fmt.Errorf("task of %s: %w", c.ID(), err)
		}
		st, err := task.Status(ctx)
		if err != nil {
			return fmt.Errorf("status of %s: %w", c.ID(), err)
		}
		switch st.Status {
		case client.Running:
			si.Running++
		case client.Paused, client.Pausing:
			si.Paused++
		default:
			si.Stopped++
		}
	}
	return nil
}
