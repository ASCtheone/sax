package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/moby/moby/api/types/network"
)

// NetworkBackend manages networks.
type NetworkBackend interface {
	NetworkList(ctx context.Context, filters map[string][]string) ([]network.Summary, error)
	NetworkInspect(ctx context.Context, ref string) (network.Inspect, error)
	NetworkCreate(ctx context.Context, req network.CreateRequest) (network.CreateResponse, error)
	NetworkRemove(ctx context.Context, ref string) error
	NetworkPrune(ctx context.Context, filters map[string][]string) (network.PruneReport, error)
	NetworkConnect(ctx context.Context, ref string, req network.ConnectRequest) error
	NetworkDisconnect(ctx context.Context, ref string, req network.DisconnectRequest) error
}

const maxNetworkBody = 1 << 20

// networks routes /networks and /networks/...
func (s *Server) networks(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/networks"), "/")
	ref, action, _ := strings.Cut(rest, "/")
	switch {
	case rest == "" && r.Method == http.MethodGet:
		s.listNetworks(w, r)
	case rest == "create" && r.Method == http.MethodPost:
		s.createNetwork(w, r)
	case rest == "prune" && r.Method == http.MethodPost:
		s.pruneNetworks(w, r)
	case action == "" && ref != "" && r.Method == http.MethodGet:
		s.inspectNetwork(w, r, ref)
	case action == "" && ref != "" && r.Method == http.MethodDelete:
		if err := s.backend.NetworkRemove(r.Context(), ref); err != nil {
			writeErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case action == "connect" && r.Method == http.MethodPost:
		var req network.ConnectRequest
		if decodeBody(w, r, &req) {
			s.done(w, s.backend.NetworkConnect(r.Context(), ref, req))
		}
	case action == "disconnect" && r.Method == http.MethodPost:
		var req network.DisconnectRequest
		if decodeBody(w, r, &req) {
			s.done(w, s.backend.NetworkDisconnect(r.Context(), ref, req))
		}
	default:
		s.notImplemented(w, r)
	}
}

// decodeBody reads a JSON request body, answering 400 when it is bad.
func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(io.LimitReader(r.Body, maxNetworkBody)).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return false
	}
	return true
}

// done answers 200 with no body, or the error.
func (s *Server) done(w http.ResponseWriter, err error) {
	if err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (s *Server) listNetworks(w http.ResponseWriter, r *http.Request) {
	f, err := parseFilters(r.URL.Query().Get("filters"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	list, err := s.backend.NetworkList(r.Context(), f)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) inspectNetwork(w http.ResponseWriter, r *http.Request, ref string) {
	n, err := s.backend.NetworkInspect(r.Context(), ref)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, n)
}

func (s *Server) createNetwork(w http.ResponseWriter, r *http.Request) {
	var req network.CreateRequest
	if !decodeBody(w, r, &req) {
		return
	}
	resp, err := s.backend.NetworkCreate(r.Context(), req)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) pruneNetworks(w http.ResponseWriter, r *http.Request) {
	f, err := parseFilters(r.URL.Query().Get("filters"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	resp, err := s.backend.NetworkPrune(r.Context(), f)
	if err != nil {
		writeErr(w, err)
		return
	}
	if resp.NetworksDeleted == nil {
		resp.NetworksDeleted = []string{}
	}
	writeJSON(w, http.StatusOK, resp)
}
