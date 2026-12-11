// Package containerfs serves a container's filesystem as the container
// sees it: its rootfs with its binds and volumes on top, in a private
// mount namespace whose one OS thread has that tree as its root. It is
// ported from dockerd's containerFSView (daemon/containerfs_linux.go,
// Apache-2.0), so paths, symlinks and mounts resolve as inside the
// container and nothing leaks to the machine.
package containerfs

import (
	"context"
	"errors"
)

// Bind is a mount the view puts on the rootfs.
type Bind struct {
	Source, Destination string
	RW                  bool
}

type future struct {
	fn  func() error
	res chan<- error
}

// View runs functions on the thread rooted in the container's tree.
type View struct {
	todo chan future
	done chan error
}

// Root is "/" for functions run in the view: the thread is rooted there.
func (v *View) Root() string { return "/" }

// Run calls fn in the view and returns its error.
func (v *View) Run(ctx context.Context, fn func() error) error {
	res := make(chan error, 1)
	select {
	case v.todo <- future{fn: fn, res: res}:
	case <-ctx.Done():
		return ctx.Err()
	}
	return <-res
}

// Go starts fn in the view without waiting for it; Close waits.
func (v *View) Go(ctx context.Context, fn func()) error {
	select {
	case v.todo <- future{fn: func() error { fn(); return nil }}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close ends the view once the functions given to it have returned.
func (v *View) Close() error {
	close(v.todo)
	return <-v.done
}

// serve runs the view's functions until Close.
func (v *View) serve() {
	defer close(v.done)
	for it := range v.todo {
		err := it.fn()
		if it.res != nil {
			it.res <- err
		}
	}
}

var errUnsupported = errors.New("container filesystems need Linux")
