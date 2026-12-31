package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// Kubelet's limits on a termination message: the file's first 4 KiB, or
// the logs' last 80 lines and 2 KiB.
const (
	maxTerminationMessage = 4096
	maxFallbackLines      = 80
	maxFallbackBytes      = 2048
)

// terminationPath is where c writes its termination message.
func terminationPath(c *corev1.Container) string {
	if c.TerminationMessagePath != "" {
		return c.TerminationMessagePath
	}
	return corev1.TerminationMessagePathDefault
}

// terminationFile makes the node file a container's run writes its
// termination message to (open to any user, as kubelet's), and is its
// path; "" without a data directory.
func (a *Agent) terminationFile(p *corev1.Pod, container string, attempt int) (string, error) {
	if a.opts.DataDir == "" {
		return "", nil
	}
	dir := filepath.Join(a.podDir(p.UID), "termination")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	file := filepath.Join(dir, fmt.Sprintf("%s-%d", container, attempt))
	if err := os.WriteFile(file, nil, 0o666); err != nil {
		return "", err
	}
	if err := os.Chmod(file, 0o666); err != nil { // past the umask
		return "", err
	}
	return file, nil
}

// readTerminationFile is a run's termination message from its file.
func readTerminationFile(file string) string {
	if file == "" {
		return ""
	}
	f, err := os.Open(file)
	if err != nil {
		return ""
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, maxTerminationMessage))
	return string(b)
}

// terminationMessage is a finished run's message: its file's, or, when
// c asks to fall back to its logs and it failed without one, its logs'
// tail.
func (a *Agent) terminationMessage(ctx context.Context, c *corev1.Container, r *run) string {
	msg := readTerminationFile(r.msgFile)
	if msg != "" || c == nil || c.TerminationMessagePolicy != corev1.TerminationMessageFallbackToLogsOnError || r.state.ExitCode == 0 {
		return msg
	}
	logs, err := a.engine.Logs(ctx, r.id, LogOptions{Tail: maxFallbackLines})
	if err != nil {
		return ""
	}
	defer logs.Close()
	b, err := io.ReadAll(logs)
	if err != nil && !errors.Is(err, io.EOF) {
		return ""
	}
	return lastBytes(b, maxFallbackBytes)
}

// lastBytes is b's last n bytes (all of them if fewer), as a string.
func lastBytes(b []byte, n int) string {
	if len(b) > n {
		b = b[len(b)-n:]
	}
	return string(bytes.ToValidUTF8(b, nil))
}

// recordTermination keeps a run's termination message once it has
// finished: from then on its status carries it.
func (w *worker) recordTermination(ctx context.Context, p *corev1.Pod, r *run, init bool) {
	if r == nil || r.state.Running || r.state.Created || r.state.FinishedAt.IsZero() || r.msgRead {
		return
	}
	name := r.state.Labels[containerLabel]
	r.state.Message = w.a.terminationMessage(ctx, specContainer(p, name, init), r)
	r.msgRead = true
}

// recordTerminations records the termination messages of the pod's
// runs that have finished.
func (w *worker) recordTerminations(ctx context.Context, p *corev1.Pod) {
	for i, runs := range []map[string]*run{w.main, w.inits, w.eph} {
		for _, r := range runs {
			w.recordTermination(ctx, p, r, i == 1)
		}
	}
}

// withTermination is the spec with the run's termination message file
// mounted where c writes it.
func withTermination(spec ContainerSpec, c *corev1.Container, file string) ContainerSpec {
	if file == "" || strings.Contains(terminationPath(c), ":") {
		return spec
	}
	spec.Binds = append(spec.Binds, file+":"+terminationPath(c))
	return spec
}
