package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/moby/moby/api/types/container"

	"github.com/asc/sax/engine/errs"
)

// CreateOptions is POST /containers/create.
type CreateOptions struct {
	Name     string
	Platform string
	Req      container.CreateRequest // Config and HostConfig are never nil
}

// StopOptions is POST /containers/{id}/stop and restart. A nil Timeout
// means the container's own (or 10s); -1 waits forever.
type StopOptions struct {
	Timeout *int
	Signal  string
}

// RemoveOptions is DELETE /containers/{id}.
type RemoveOptions struct {
	Force   bool
	Volumes bool
}

// ContainerListOptions is GET /containers/json.
type ContainerListOptions struct {
	All     bool
	Limit   int
	Filters map[string][]string
}

// ContainerLifecycle creates, runs and removes containers.
type ContainerLifecycle interface {
	CreateContainer(ctx context.Context, o CreateOptions) (container.CreateResponse, error)
	StartContainer(ctx context.Context, ref string) error
	StopContainer(ctx context.Context, ref string, o StopOptions) error
	RestartContainer(ctx context.Context, ref string, o StopOptions) error
	KillContainer(ctx context.Context, ref, signal string) error
	RemoveContainer(ctx context.Context, ref string, o RemoveOptions) error
	RenameContainer(ctx context.Context, ref, name string) error
	PauseContainer(ctx context.Context, ref string) error
	UnpauseContainer(ctx context.Context, ref string) error
	WaitContainer(ctx context.Context, ref string, cond container.WaitCondition) (<-chan container.WaitResponse, error)
	PruneContainers(ctx context.Context, filters map[string][]string) (container.PruneReport, error)
	UpdateContainer(ctx context.Context, ref string, upd container.UpdateConfig) (container.UpdateResponse, error)
	// CommitContainer makes an image of a container; it returns its ID.
	CommitContainer(ctx context.Context, o CommitOptions) (string, error)
}

// ContainerQuery reads container state and output.
type ContainerQuery interface {
	ListContainers(ctx context.Context, o ContainerListOptions) ([]container.Summary, error)
	InspectContainer(ctx context.Context, ref string) (container.InspectResponse, error)
	ContainerLogs(ctx context.Context, ref string, o LogsOptions) (LogStream, error)
	ContainerTop(ctx context.Context, ref, psArgs string) (container.TopResponse, error)
	// ContainerStats calls emit with each sample until the stream ends, the
	// container is removed, ctx is done or emit fails.
	ContainerStats(ctx context.Context, ref string, o StatsOptions, emit func(container.StatsResponse) error) error
	// ContainerChanges is what a container changed in its rootfs.
	ContainerChanges(ctx context.Context, ref string) ([]container.FilesystemChange, error)
}

// ContainerBackend manages containers.
type ContainerBackend interface {
	ContainerLifecycle
	ContainerQuery
	ContainerIO
	ContainerArchive
}

const maxCreateBody = 4 << 20

// containers routes /containers/...; IDs and names never contain "/".
func (s *Server) containers(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/containers/")
	ref, action, _ := strings.Cut(rest, "/")
	switch {
	case rest == "create" && r.Method == http.MethodPost:
		s.createContainer(w, r)
	case rest == "json" && r.Method == http.MethodGet:
		s.listContainers(w, r)
	case rest == "prune" && r.Method == http.MethodPost:
		s.pruneContainers(w, r)
	case action == "" && r.Method == http.MethodDelete:
		s.removeContainer(w, r, ref)
	case action == "json" && r.Method == http.MethodGet:
		s.inspectContainer(w, r, ref)
	case action == "logs" && r.Method == http.MethodGet:
		s.containerLogs(w, r, ref)
	case action == "top" && r.Method == http.MethodGet:
		s.containerTop(w, r, ref)
	case action == "stats" && r.Method == http.MethodGet:
		s.containerStats(w, r, ref)
	case action == "archive" && (r.Method == http.MethodHead || r.Method == http.MethodGet || r.Method == http.MethodPut):
		s.containerArchive(w, r, ref)
	case action == "export" && r.Method == http.MethodGet:
		s.containerExport(w, r, ref)
	case action == "changes" && r.Method == http.MethodGet:
		s.containerChanges(w, r, ref)
	case action == "update" && r.Method == http.MethodPost:
		s.updateContainer(w, r, ref)
	case action == "attach/ws" && r.Method == http.MethodGet:
		s.attachWebsocket(w, r, ref)
	case action == "attach" && r.Method == http.MethodPost:
		s.attachContainer(w, r, ref)
	case action == "resize" && r.Method == http.MethodPost:
		s.resizeContainer(w, r, ref)
	case action == "exec" && r.Method == http.MethodPost:
		s.createExec(w, r, ref)
	case r.Method == http.MethodPost:
		s.containerAction(w, r, ref, action)
	default:
		s.notImplemented(w, r)
	}
}

func (s *Server) containerAction(w http.ResponseWriter, r *http.Request, ref, action string) {
	ctx, q := r.Context(), r.URL.Query()
	var err error
	switch action {
	case "start":
		err = s.backend.StartContainer(ctx, ref)
	case "stop", "restart":
		o, perr := parseStopOptions(q.Get("t"), q.Get("timeout"), q.Get("signal"))
		if perr != nil {
			writeErr(w, perr)
			return
		}
		if action == "stop" {
			err = s.backend.StopContainer(ctx, ref, o)
		} else {
			err = s.backend.RestartContainer(ctx, ref, o)
		}
	case "kill":
		err = s.backend.KillContainer(ctx, ref, q.Get("signal"))
	case "pause":
		err = s.backend.PauseContainer(ctx, ref)
	case "unpause":
		err = s.backend.UnpauseContainer(ctx, ref)
	case "rename":
		if q.Get("name") == "" {
			writeError(w, http.StatusBadRequest, "new name is required")
			return
		}
		err = s.backend.RenameContainer(ctx, ref, q.Get("name"))
	case "wait":
		s.waitContainer(w, r, ref)
		return
	default:
		s.notImplemented(w, r)
		return
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func parseStopOptions(t, timeout, signal string) (StopOptions, error) {
	o := StopOptions{Signal: signal}
	if t == "" {
		t = timeout
	}
	if t != "" {
		n, err := strconv.Atoi(t)
		if err != nil {
			return o, errs.Invalid("invalid timeout: " + t)
		}
		o.Timeout = &n
	}
	return o, nil
}

func (s *Server) createContainer(w http.ResponseWriter, r *http.Request) {
	var req container.CreateRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, maxCreateBody)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid container config: "+err.Error())
		return
	}
	if req.Config == nil {
		req.Config = &container.Config{}
	}
	if req.HostConfig == nil {
		req.HostConfig = &container.HostConfig{}
	}
	q := r.URL.Query()
	resp, err := s.backend.CreateContainer(r.Context(), CreateOptions{Name: q.Get("name"), Platform: q.Get("platform"), Req: req})
	if err != nil {
		writeErr(w, err)
		return
	}
	if resp.Warnings == nil {
		resp.Warnings = []string{}
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) listContainers(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f, err := parseFilters(q.Get("filters"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	list, err := s.backend.ListContainers(r.Context(), ContainerListOptions{All: parseBool(q.Get("all")), Limit: limit, Filters: f})
	if err != nil {
		writeErr(w, err)
		return
	}
	if list == nil {
		list = []container.Summary{}
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) inspectContainer(w http.ResponseWriter, r *http.Request, ref string) {
	resp, err := s.backend.InspectContainer(r.Context(), ref)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) removeContainer(w http.ResponseWriter, r *http.Request, ref string) {
	q := r.URL.Query()
	o := RemoveOptions{Force: parseBool(q.Get("force")), Volumes: parseBool(q.Get("v"))}
	if err := s.backend.RemoveContainer(r.Context(), ref, o); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) pruneContainers(w http.ResponseWriter, r *http.Request) {
	f, err := parseFilters(r.URL.Query().Get("filters"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	resp, err := s.backend.PruneContainers(r.Context(), f)
	if err != nil {
		writeErr(w, err)
		return
	}
	if resp.ContainersDeleted == nil {
		resp.ContainersDeleted = []string{}
	}
	writeJSON(w, http.StatusOK, resp)
}

// waitContainer sends the headers at once (docker run waits for them
// before starting the container), then the exit status.
func (s *Server) waitContainer(w http.ResponseWriter, r *http.Request, ref string) {
	cond := container.WaitCondition(r.URL.Query().Get("condition"))
	switch cond {
	case "":
		cond = container.WaitConditionNotRunning
	case container.WaitConditionNotRunning, container.WaitConditionNextExit, container.WaitConditionRemoved:
	default:
		writeError(w, http.StatusBadRequest, "invalid condition: "+string(cond))
		return
	}
	ctx, cancel := s.streamContext(r)
	defer cancel()
	ch, err := s.backend.WaitContainer(ctx, ref, cond)
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	select {
	case resp := <-ch:
		_ = json.NewEncoder(w).Encode(resp)
	case <-ctx.Done():
	}
}

func (s *Server) containerTop(w http.ResponseWriter, r *http.Request, ref string) {
	resp, err := s.backend.ContainerTop(r.Context(), ref, r.URL.Query().Get("ps_args"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// updateContainer is docker update: resources and restart policy.
func (s *Server) updateContainer(w http.ResponseWriter, r *http.Request, ref string) {
	var upd container.UpdateConfig
	if err := json.NewDecoder(io.LimitReader(r.Body, maxCreateBody)).Decode(&upd); err != nil {
		writeError(w, http.StatusBadRequest, "invalid update: "+err.Error())
		return
	}
	resp, err := s.backend.UpdateContainer(r.Context(), ref, upd)
	if err != nil {
		writeErr(w, err)
		return
	}
	if resp.Warnings == nil {
		resp.Warnings = []string{}
	}
	writeJSON(w, http.StatusOK, resp)
}
