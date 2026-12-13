package containers

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/moby/moby/api/types/container"

	"github.com/asc/sax/engine/errs"
)

const defaultPSArgs = "-ef"

// runPS runs ps in the machine, where container processes are visible
// with their own PIDs. A variable for tests.
var runPS = func(ctx context.Context, args []string) ([]byte, error) {
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "ps", args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("error running ps: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// ContainerTop implements api.ContainerBackend: like dockerd, it runs ps
// (default -ef) and keeps the rows of the container's processes.
func (m *Manager) ContainerTop(ctx context.Context, ref, psArgs string) (container.TopResponse, error) {
	r, err := m.store.Get(ref)
	if err != nil {
		return container.TopResponse{}, err
	}
	if psArgs == "" {
		psArgs = defaultPSArgs
	}
	if err := validatePSArgs(psArgs); err != nil {
		return container.TopResponse{}, errs.Invalid(err.Error())
	}
	task, _ := m.runningTask(r.ID)
	if task == nil {
		return container.TopResponse{}, errs.Conflict(fmt.Sprintf("container %s is not running", r.ID))
	}
	if m.runtimes.IsVM(r.HostConfig.Runtime) { // the machine sees only the VM
		return container.TopResponse{}, errs.Conflict("top is not supported for a container in its own VM (isolation vm): use docker exec ps")
	}
	pids, err := task.Pids(ctx)
	if err != nil {
		return container.TopResponse{}, fmt.Errorf("list processes: %w", err)
	}
	out, err := runPS(ctx, strings.Split(psArgs, " "))
	if err != nil {
		return container.TopResponse{}, err
	}
	return parsePS(out, pids)
}

var psKeyValue = regexp.MustCompile(`\s+(\S*)=\s*(PID\S*)`)

// validatePSArgs refuses renaming a column to PID (dockerd's check): the
// rows are matched on that column.
func validatePSArgs(args string) error {
	for _, g := range psKeyValue.FindAllStringSubmatch(args, -1) {
		if g[1] != "pid" {
			return fmt.Errorf("specifying %q is not allowed", g[1]+"="+g[2])
		}
	}
	return nil
}

// parsePS keeps the header and the rows whose PID is one of pids. Thread
// rows (PID "-", with ps -m) follow their process. The last column takes
// the rest of the line, since a command has spaces.
func parsePS(out []byte, pids []int) (container.TopResponse, error) {
	lines := strings.Split(string(out), "\n")
	resp := container.TopResponse{Titles: fieldsASCII(lines[0]), Processes: [][]string{}}
	col := slices.Index(resp.Titles, "PID")
	if col < 0 {
		return container.TopResponse{}, fmt.Errorf("couldn't find PID field in ps output")
	}
	keep := false
	for _, line := range lines[1:] {
		f := fieldsASCII(line)
		if len(f) <= col {
			continue
		}
		if f[col] == "-" {
			if keep {
				resp.Processes = append(resp.Processes, row(f, len(resp.Titles)))
			}
			continue
		}
		p, err := strconv.Atoi(f[col])
		if err != nil {
			return container.TopResponse{}, fmt.Errorf("unexpected pid %q: %w", f[col], err)
		}
		if keep = slices.Contains(pids, p); keep {
			resp.Processes = append(resp.Processes, row(f, len(resp.Titles)))
		}
	}
	return resp, nil
}

func row(f []string, n int) []string {
	for len(f) < n {
		f = append(f, "")
	}
	if len(f) == n {
		return f
	}
	return append(slices.Clone(f[:n-1]), strings.Join(f[n-1:], " "))
}

// fieldsASCII splits on ASCII spaces only: a command may hold other
// whitespace.
func fieldsASCII(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\v' || r == '\f'
	})
}
