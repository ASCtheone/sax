package containers

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/events"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
)

const stdinChunk = 32 << 10

// AttachContainer implements api.ContainerBackend. It works on a created
// container too: docker run attaches before it starts. The session ends
// when the container exits, the client goes away, or it detaches.
func (m *Manager) AttachContainer(ctx context.Context, ref string, o api.AttachOptions, open api.OpenStreams) error {
	r, err := m.store.Get(ref)
	if err != nil {
		return err
	}
	keys, err := parseDetachKeys(o.DetachKeys)
	if err != nil {
		return errs.Invalid(err.Error())
	}
	m.mu.Lock()
	r, err = m.store.Get(r.ID) // status and events read together
	if err != nil {
		m.mu.Unlock()
		return err
	}
	n := m.noteLocked(r.ID)
	exit, removed := n.exit, n.removed
	h := m.hubLocked(r.ID)
	m.mu.Unlock()
	// dockerd lets clients attach to stopped containers (docker start -a
	// attaches first); only containers on their way out are refused.
	if o.Stream && (r.State.Status == container.StateRemoving || r.State.Status == container.StateDead) {
		return errs.Conflict(fmt.Sprintf("container %s is being removed", r.ID[:12]))
	}
	if r.State.Status == container.StatePaused {
		return errs.Conflict(fmt.Sprintf("container %s is paused, unpause the container before attach", r.ID))
	}
	st, err := open(r.Config.Tty)
	if err != nil {
		return err
	}
	if o.Logs {
		m.replayLogs(r, o, st)
	}
	if !o.Stream {
		return nil
	}
	m.emit(r, events.ActionAttach, nil)
	if o.Stdout {
		defer h.stdout.add(st.Stdout)()
	}
	if o.Stderr && !r.Config.Tty {
		defer h.stderr.add(st.Stderr)()
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		m.pumpStdin(ctx, r, o.Stdin, st.Stdin, h, keys)
	}()
	select {
	case <-exit.done: // includes a failed start
	case <-removed.done:
	case <-ended:
	case <-ctx.Done():
	}
	return nil
}

func (m *Manager) replayLogs(r Record, o api.AttachOptions, st api.Streams) {
	entries, err := readLog(m.logPath(r.ID), api.LogsOptions{Stdout: o.Stdout, Stderr: o.Stderr, Tail: -1}, -1)
	if err != nil {
		return
	}
	for _, e := range entries {
		w := st.Stdout
		if e.Stream == "stderr" && !r.Config.Tty {
			w = st.Stderr
		}
		_, _ = w.Write(e.Line)
	}
}

// pumpStdin forwards client input. It returns when the connection fails
// or the user detached. EOF is a half-close, not a disconnect: the docker
// CLI half-closes at once when it sends no stdin, so EOF only ends the
// input (closing the container's stdin when it is StdinOnce).
func (m *Manager) pumpStdin(ctx context.Context, r Record, wantStdin bool, in io.Reader, h *hub, keys []byte) {
	if !wantStdin || !r.Config.OpenStdin {
		if _, err := io.Copy(io.Discard, in); err == nil {
			<-ctx.Done()
		}
		return
	}
	if !r.Config.Tty {
		keys = nil // binary data: dockerd scans for detach keys only with a TTY
	}
	scan := &detachScanner{keys: keys}
	buf := make([]byte, stdinChunk)
	for {
		n, err := in.Read(buf)
		if n > 0 {
			out, detached := scan.scan(buf[:n])
			if len(out) > 0 && h.writeStdin(out) != nil {
				return
			}
			if detached {
				return
			}
		}
		if errors.Is(err, io.EOF) {
			if r.Config.StdinOnce {
				m.closeStdin(ctx, r.ID, h)
			}
			<-ctx.Done() // keep streaming output until exit or disconnect
			return
		}
		if err != nil {
			return
		}
	}
}

func (m *Manager) closeStdin(ctx context.Context, id string, h *hub) {
	h.closeStdin()
	if task, _ := m.runningTask(id); task != nil {
		_ = task.CloseStdin(ctx)
	}
}

// ResizeContainer implements api.ContainerBackend.
func (m *Manager) ResizeContainer(ctx context.Context, ref string, height, width uint) error {
	r, err := m.store.Get(ref)
	if err != nil {
		return err
	}
	task, _ := m.runningTask(r.ID)
	if task == nil {
		return errs.Conflict(fmt.Sprintf("container %s is not running", r.ID[:12]))
	}
	if err := task.Resize(ctx, uint32(width), uint32(height)); err != nil {
		return fmt.Errorf("resize: %w", err)
	}
	return nil
}
