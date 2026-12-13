package cmm

import (
	"context"
	"fmt"
	"io"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// AttachEngine is the Docker API RunAttached needs.
type AttachEngine interface {
	ContainerAttach(ctx context.Context, id string, o client.ContainerAttachOptions) (client.ContainerAttachResult, error)
	ContainerWait(ctx context.Context, id string, o client.ContainerWaitOptions) client.ContainerWaitResult
	ContainerStart(ctx context.Context, id string, o client.ContainerStartOptions) (client.ContainerStartResult, error)
}

// AttachOptions say how a created container is run attached.
type AttachOptions struct {
	TTY, Interactive bool
	// BeforeAttach runs just before attaching (e.g. a raw terminal);
	// restore undoes it.
	BeforeAttach func() (restore func(), err error)
}

// RunAttached starts a created container attached (attaching first, so no
// output is missed) and returns its exit code.
func RunAttached(ctx context.Context, e AttachEngine, id string, o AttachOptions, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if o.BeforeAttach != nil {
		restore, err := o.BeforeAttach()
		if err != nil {
			return 0, err
		}
		defer restore()
	}
	att, err := e.ContainerAttach(ctx, id, client.ContainerAttachOptions{Stream: true, Stdin: o.Interactive, Stdout: true, Stderr: true})
	if err != nil {
		return 0, fmt.Errorf("attach: %w", err)
	}
	defer att.Close()
	wait := e.ContainerWait(ctx, id, client.ContainerWaitOptions{Condition: container.WaitConditionNextExit})
	if _, err := e.ContainerStart(ctx, id, client.ContainerStartOptions{}); err != nil {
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
