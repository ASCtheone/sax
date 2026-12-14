package containers

import (
	"context"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/egress"
)

// SetNetworkCredentials implements api.CredentialBackend.
func (m *Manager) SetNetworkCredentials(_ context.Context, ref string, req api.CredentialsRequest) (api.CredentialsResponse, error) {
	creds := make([]egress.Credential, 0, len(req.Credentials))
	for _, c := range req.Credentials {
		creds = append(creds, egress.Credential{Host: c.Host, Port: c.Port, Header: c.Header, Value: c.Value})
	}
	f, err := m.nets.SetCredentials(ref, creds)
	if err != nil {
		return api.CredentialsResponse{}, err
	}
	return api.CredentialsResponse{CACert: f.CACert, CAFile: f.CAFile, BundleFile: f.BundleFile}, nil
}
