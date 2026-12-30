package cli

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/asc/sax/kube/internal/apiserver"
	"github.com/asc/sax/kube/internal/failover"
	"github.com/asc/sax/kube/internal/join"
	"github.com/asc/sax/kube/internal/pki"
	"github.com/asc/sax/kube/internal/replica"
	"github.com/asc/sax/kube/internal/store"
)

// The Raft state, in the data directory: raftDir holds the log
// (raft.db), this server's id, and, for a server that joined, the
// members it joined.
const (
	raftDir         = "raft"
	raftIDFile      = "id"
	raftJoinFile    = "join.json"
	raftClusterFile = "cluster"
)

// apiServiceEvery is how often the leader points the kubernetes service
// at the servers it reaches.
var apiServiceEvery = 10 * time.Second

// raftID is this server's Raft id, made on first use.
func raftID(dir string) (uint64, error) {
	p := filepath.Join(dir, raftDir, raftIDFile)
	b, err := os.ReadFile(p)
	if err == nil {
		id, err := strconv.ParseUint(strings.TrimSpace(string(b)), 16, 64)
		if err != nil || id == 0 {
			return 0, fmt.Errorf("%s: not a server id", p)
		}
		return id, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	id, err := newRaftID()
	if err != nil {
		return 0, err
	}
	return id, writeRaftID(dir, id)
}

func newRaftID() (uint64, error) {
	var b [8]byte
	for {
		if _, err := rand.Read(b[:]); err != nil {
			return 0, err
		}
		if id := binary.BigEndian.Uint64(b[:]); id != 0 {
			return id, nil
		}
	}
}

func writeRaftID(dir string, id uint64) error {
	if err := os.MkdirAll(filepath.Join(dir, raftDir), 0o700); err != nil {
		return err
	}
	return pki.WriteFile(filepath.Join(dir, raftDir, raftIDFile), []byte(strconv.FormatUint(id, 16)+"\n"), 0o600)
}

// writeJoin records the cluster a server joined and its members, for its
// first start.
func writeJoin(dir, cluster string, members []join.Member) error {
	b, err := json.Marshal(members)
	if err != nil {
		return err
	}
	if err := pki.WriteFile(filepath.Join(dir, raftDir, raftClusterFile), []byte(cluster+"\n"), 0o600); err != nil {
		return err
	}
	return pki.WriteFile(filepath.Join(dir, raftDir, raftJoinFile), b, 0o600)
}

// clusterID is the cluster's id: the one this server joined, or a new
// one for a new cluster.
func clusterID(dir string) (string, error) {
	p := filepath.Join(dir, raftDir, raftClusterFile)
	if b, err := os.ReadFile(p); err == nil {
		if id := strings.TrimSpace(string(b)); id != "" {
			return id, nil
		}
		return "", fmt.Errorf("%s: empty", p)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	n, err := newRaftID()
	if err != nil {
		return "", err
	}
	id := strconv.FormatUint(n, 16)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return "", err
	}
	return id, pki.WriteFile(p, []byte(id+"\n"), 0o600)
}

// startReplica runs this server's replica of the store: a new cluster
// of one, unless it joined one (join.json) or ran before.
func startReplica(dir string, st *store.Store, self replica.Member, client *tls.Config, logf func(string, ...any)) (*replica.Replica, *replica.HTTP, error) {
	cluster, err := clusterID(dir)
	if err != nil {
		return nil, nil, err
	}
	tr := replica.NewHTTP(self.ID, &http.Client{Transport: &http.Transport{TLSClientConfig: client}}, logf)
	tr.SetCluster(cluster)
	cfg := replica.Config{ID: self.ID, Dir: filepath.Join(dir, raftDir), Store: st, Transport: tr, Logf: logf}
	b, err := os.ReadFile(filepath.Join(cfg.Dir, raftJoinFile))
	switch {
	case err == nil:
		var joined []join.Member
		if err := json.Unmarshal(b, &joined); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", raftJoinFile, err)
		}
		for _, m := range joined {
			cfg.Join = append(cfg.Join, replica.Member(m))
		}
	case errors.Is(err, os.ErrNotExist):
		cfg.Bootstrap = []replica.Member{self}
	default:
		return nil, nil, err
	}
	rep, err := replica.Start(cfg)
	if err != nil {
		return nil, nil, err
	}
	tr.SetReceiver(rep)
	if ms := rep.Members(); len(ms) == 1 && ms[0].ID == self.ID {
		_ = rep.Campaign(context.Background()) // alone: no need to wait for an election
	}
	for _, m := range rep.Members() {
		if m.ID == self.ID && m.URL != self.URL {
			logf("this server's peers reach it at %s, not %s: keep --advertise-address and --listen as they were", m.URL, self.URL)
		}
	}
	return rep, tr, nil
}

// waitStore waits until the replicated store answers: a leader is
// elected and this server caught up.
func waitStore(ctx context.Context, rep *replica.Replica, logf func(string, ...any)) error {
	start := time.Now()
	for {
		_, err := rep.Get("/")
		if err == nil || errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if !errors.Is(err, replica.ErrUnavailable) {
			return err
		}
		logf("waiting for the control plane's quorum (%s): %v", time.Since(start).Round(time.Second), err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// peersOnly lets only control-plane servers (the admin's certificate,
// which each has) send Raft messages.
func peersOnly(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 ||
			!slices.Contains(r.TLS.VerifiedChains[0][0].Subject.Organization, pki.AdminGroup) {
			http.Error(w, "control-plane servers only", http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// controlPlane is what a server joining the control plane gets.
type controlPlane struct {
	*pki.PKI
	rep     *replica.Replica
	cluster string
}

func (c controlPlane) ClusterID() string { return c.cluster }

// AddMember adds a server; one rejoining (a new id at its old address,
// or its id at a new one) replaces its old self.
func (c controlPlane) AddMember(ctx context.Context, m join.Member) ([]join.Member, error) {
	for _, cur := range c.rep.Members() {
		if cur.ID == m.ID && cur.URL == m.URL {
			return joinMembers(c.rep.Members()), nil
		}
		if cur.ID != m.ID && cur.URL != m.URL {
			continue
		}
		if cur.ID == c.rep.ID() {
			return nil, fmt.Errorf("%s is this server", m.URL)
		}
		if err := c.rep.RemoveMember(ctx, cur.ID); err != nil {
			return nil, fmt.Errorf("remove the old server at %s: %w", cur.URL, err)
		}
	}
	if err := c.rep.AddMember(ctx, replica.Member(m)); err != nil {
		return nil, err
	}
	return joinMembers(c.rep.Members()), nil
}

func joinMembers(ms []replica.Member) []join.Member {
	out := make([]join.Member, len(ms))
	for i, m := range ms {
		out[i] = join.Member(m)
	}
	return out
}

// serveAPIService keeps the kubernetes service's endpoints at the
// servers the leader reaches, while this server leads; and, on every
// server, the servers' list this machine's kubectl fails over with.
func serveAPIService(ctx context.Context, srv *apiserver.Server, rep *replica.Replica, advertise netip.AddrPort, list *failover.Dialer, logf func(string, ...any)) {
	t := time.NewTicker(apiServiceEvery)
	defer t.Stop()
	for {
		var hps []string
		for _, m := range rep.Members() {
			if hp, err := failover.HostPort(m.URL); err == nil {
				hps = append(hps, hp)
			}
		}
		if err := list.Set(hps); err != nil {
			logf("%v", err)
		}
		if advertise.IsValid() && rep.IsLeader() {
			if err := srv.EnsureAPIService(advertise, memberAddrs(rep.Reachable())...); err != nil {
				logf("the kubernetes service: %v", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// memberAddrs is the members' IPv4 addresses (those whose URL has one).
func memberAddrs(ms []replica.Member) []netip.Addr {
	var out []netip.Addr
	for _, m := range ms {
		u, err := url.Parse(m.URL)
		if err != nil {
			continue
		}
		if a, err := netip.ParseAddr(u.Hostname()); err == nil && a.Is4() {
			out = append(out, a)
		}
	}
	return out
}
