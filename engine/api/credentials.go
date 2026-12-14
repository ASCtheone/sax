package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
)

// SandboxCredential is a header the sandbox network's proxy sets on its
// requests to Host:Port.
type SandboxCredential struct {
	Host   string
	Port   int
	Header string
	Value  string
}

// CredentialsRequest is PUT /sax/networks/{ref}/credentials' body.
type CredentialsRequest struct {
	Credentials []SandboxCredential
}

// CredentialsResponse is the network's CA: its certificate, and where the
// engine wrote it alone and in a bundle after the host's roots (paths on
// the engine's host, to bind-mount into the sandbox).
type CredentialsResponse struct {
	CACert     string
	CAFile     string
	BundleFile string
}

// CredentialBackend sets sandbox networks' credentials. PUT
// /sax/networks/{ref}/credentials is sax's own endpoint: the values stay
// in the engine's memory, never in the network's options or inspect.
type CredentialBackend interface {
	SetNetworkCredentials(ctx context.Context, ref string, req CredentialsRequest) (CredentialsResponse, error)
}

const maxCredentialsBody = 1 << 20

func (s *Server) setNetworkCredentials(w http.ResponseWriter, r *http.Request) {
	b, ok := s.backend.(CredentialBackend)
	if !ok {
		s.notImplemented(w, r)
		return
	}
	var req CredentialsRequest
	// no decode error text: it could quote the body, a secret
	if err := json.NewDecoder(io.LimitReader(r.Body, maxCredentialsBody)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid credentials request body")
		return
	}
	resp, err := b.SetNetworkCredentials(r.Context(), r.PathValue("ref"), req)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}
