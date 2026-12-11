package cmm

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/client"
)

// LogsOptions are docker compose logs's flags that sax cmm takes.
type LogsOptions struct {
	Follow     bool
	Timestamps bool
	NoPrefix   bool
	Tail       string // "all" or a count
	Since      string // only lines after this (unix seconds, fractions allowed)
	Services   []string
}

// Logs prints the project's container logs, each line prefixed with its
// container's name like docker compose; with Follow it returns when every
// stream ended (the containers stopped) or ctx is done.
func (r *Runner) Logs(ctx context.Context, w io.Writer, o LogsOptions) error {
	var cs []namedContainer
	for _, name := range r.selected(o.Services) {
		list, err := r.serviceContainers(ctx, name)
		if err != nil {
			return err
		}
		for _, c := range list {
			cs = append(cs, namedContainer{id: c.ID, name: displayName(c)})
		}
	}
	width := 0
	for _, c := range cs {
		width = max(width, len(c.name))
	}
	out := &lockedWriter{w: w}
	var wg sync.WaitGroup
	errs := make(chan error, len(cs))
	for _, c := range cs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			prefix := ""
			if !o.NoPrefix {
				prefix = fmt.Sprintf("%-*s | ", width, c.name)
			}
			if err := r.streamLogs(ctx, c.id, prefix, out, o); err != nil && ctx.Err() == nil {
				errs <- fmt.Errorf("logs %s: %w", c.name, err)
			}
		}()
	}
	wg.Wait()
	close(errs)
	return <-errs
}

type namedContainer struct{ id, name string }

// selected is the services named, or all of the project's.
func (r *Runner) selected(names []string) []string {
	if len(names) > 0 {
		return names
	}
	return r.Project.ServiceNames()
}

func (r *Runner) streamLogs(ctx context.Context, id, prefix string, out *lockedWriter, o LogsOptions) error {
	insp, err := r.Engine.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return err
	}
	tail := o.Tail
	if tail == "" {
		tail = "all"
	}
	rc, err := r.Engine.ContainerLogs(ctx, id, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true,
		Follow: o.Follow, Timestamps: o.Timestamps, Tail: tail, Since: o.Since})
	if err != nil {
		return err
	}
	defer rc.Close()
	lw := &lineWriter{prefix: prefix, out: out}
	defer lw.flush()
	if insp.Container.Config != nil && insp.Container.Config.Tty {
		_, err = io.Copy(lw, rc)
	} else {
		_, err = stdcopy.StdCopy(lw, lw, rc)
	}
	return err
}

// lockedWriter serializes whole lines from several streams.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) writeLine(b []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = l.w.Write(b)
}

// lineWriter prefixes each complete line and passes it on whole.
type lineWriter struct {
	prefix string
	out    *lockedWriter
	buf    bytes.Buffer
}

func (l *lineWriter) Write(p []byte) (int, error) {
	l.buf.Write(p)
	for {
		i := bytes.IndexByte(l.buf.Bytes(), '\n')
		if i < 0 {
			return len(p), nil
		}
		line := l.buf.Next(i + 1)
		l.out.writeLine([]byte(l.prefix + strings.TrimRight(string(line), "\r\n") + "\n"))
	}
}

func (l *lineWriter) flush() {
	if l.buf.Len() > 0 {
		l.out.writeLine([]byte(l.prefix + l.buf.String() + "\n"))
		l.buf.Reset()
	}
}
