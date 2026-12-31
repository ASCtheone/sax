package join

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// ControlPlanePath is where a server joins the control plane.
const ControlPlanePath = "/sax/v1/join/control-plane"

// Member is a control-plane server: its Raft id and the URL its peers
// reach it at.
type Member struct {
	ID  uint64 `json:"id"`
	URL string `json:"url"`
}

// ControlPlaneRequest is what a joining server sends.
type ControlPlaneRequest struct {
	ID  uint64 `json:"id"`
	URL string `json:"url"`
}

// ControlPlaneResponse is the cluster's CA, with its key, and its servers
// (the new one among them), all PEM.
type ControlPlaneResponse struct {
	CA      string   `json:"ca"`
	CAKey   string   `json:"caKey"`
	Members []Member `json:"members"`
	// Cluster is the cluster's id, which its servers' messages carry.
	Cluster string `json:"cluster"`
	// SAKey is the service-account signing key (PEM): every server signs
	// and checks tokens with it. Servers before k5.4 send none.
	SAKey string `json:"saKey,omitempty"`
}

// Cluster is the control plane a server joins.
type Cluster interface {
	CAPEM() ([]byte, error)
	CAKeyPEM() ([]byte, error)
	// SAKeyPEM is the service-account signing key.
	SAKeyPEM() ([]byte, error)
	// ClusterID is the cluster's id.
	ClusterID() string
	// AddMember adds the server and is the servers then.
	AddMember(ctx context.Context, m Member) ([]Member, error)
}

// ControlPlaneHandler serves ControlPlanePath to a holder of a valid
// control-plane token, or an admin.
func ControlPlaneHandler(tokens *Tokens, c Cluster, logf func(string, ...any)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		who, ok := allowedControlPlane(r, tokens)
		if !ok {
			http.Error(w, who, http.StatusUnauthorized)
			return
		}
		var req ControlPlaneRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(&req); err != nil {
			http.Error(w, "a join request is JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
		if err := checkMember(req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		members, err := c.AddMember(r.Context(), Member(req))
		if err != nil {
			http.Error(w, "add the server: "+err.Error(), http.StatusServiceUnavailable)
			return
		}
		ca, err := c.CAPEM()
		var key []byte
		var saKey []byte
		if err == nil {
			key, err = c.CAKeyPEM()
		}
		if err == nil {
			saKey, err = c.SAKeyPEM()
		}
		if err != nil {
			http.Error(w, "no CA or service-account key", http.StatusInternalServerError)
			return
		}
		logf("control plane: server %x at %s joined, for %s", req.ID, req.URL, who)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ControlPlaneResponse{CA: string(ca), CAKey: string(key), Members: members, Cluster: c.ClusterID(), SAKey: string(saKey)})
	})
}

func checkMember(m ControlPlaneRequest) error {
	if m.ID == 0 {
		return errors.New("a server's id is not 0")
	}
	u, err := url.Parse(m.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.Port() == "" || (u.Path != "" && u.Path != "/") {
		return fmt.Errorf("url %q: https://ADDRESS:PORT", m.URL)
	}
	return nil
}

func allowedControlPlane(r *http.Request, tokens *Tokens) (string, bool) {
	if r.TLS != nil && len(r.TLS.VerifiedChains) > 0 {
		if c := r.TLS.VerifiedChains[0][0]; containsString(c.Subject.Organization, AdminGroup) {
			return "admin " + c.Subject.CommonName, true
		}
	}
	auth, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return "a control-plane join token is required (sax k token create --control-plane)", false
	}
	tok, err := ParseToken(auth)
	if err != nil || !tokens.ValidControlPlane(tok) {
		return "the token is invalid, has expired or isn't a control-plane token (sax k token create --control-plane)", false
	}
	return "token " + tok.ID, true
}

// JoinControlPlane adds server id, which its peers reach at url, to the
// control plane, and is what it needs to run.
func (c Client) JoinControlPlane(ctx context.Context, id uint64, url string) (ControlPlaneResponse, error) {
	hc, err := c.client(ctx)
	if err != nil {
		return ControlPlaneResponse{}, err
	}
	body, _ := json.Marshal(ControlPlaneRequest{ID: id, URL: url})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(c.Server, "/")+ControlPlanePath, bytes.NewReader(body))
	if err != nil {
		return ControlPlaneResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return ControlPlaneResponse{}, fmt.Errorf("join %s: %w", c.Server, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if resp.StatusCode != http.StatusOK {
		return ControlPlaneResponse{}, fmt.Errorf("join %s: %s: %s", c.Server, resp.Status, strings.TrimSpace(string(b)))
	}
	var out ControlPlaneResponse
	if err := json.Unmarshal(b, &out); err != nil {
		return ControlPlaneResponse{}, fmt.Errorf("join %s: %w", c.Server, err)
	}
	if out.CA == "" || out.CAKey == "" || len(out.Members) == 0 || out.Cluster == "" {
		return ControlPlaneResponse{}, fmt.Errorf("join %s: an incomplete answer", c.Server)
	}
	return out, nil
}
