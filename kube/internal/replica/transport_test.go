package replica

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	pb "go.etcd.io/raft/v3/raftpb"

	"github.com/asc/sax/kube/internal/store"
)

// httpServer is a server whose replica talks over HTTP.
func httpServer(t *testing.T, id uint64, tr *HTTP, boot []Member, tune func(*Config)) *server {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := testConfig(id, dir, st, tr)
	cfg.Bootstrap, cfg.Logf = boot, t.Logf
	if tune != nil {
		tune(&cfg)
	}
	r, err := Start(cfg)
	if err != nil {
		t.Fatal(err)
	}
	tr.SetReceiver(r)
	t.Cleanup(func() { tr.Close(); r.Stop(); st.Close() })
	return &server{id: id, dir: dir, st: st, r: r}
}

func TestHTTPCluster(t *testing.T) {
	small := func(c *Config) { c.SnapshotEvery, c.SnapshotKeep = 5, 2 }
	trs := map[uint64]*HTTP{}
	var boot []Member
	for id := uint64(1); id <= 4; id++ {
		tr := NewHTTP(id, http.DefaultClient, t.Logf)
		tr.SetCluster("test")
		srv := httptest.NewServer(tr)
		t.Cleanup(srv.Close)
		trs[id] = tr
		if id <= 3 {
			boot = append(boot, Member{ID: id, URL: srv.URL + "/"})
		} else {
			boot = append(boot, Member{ID: id, URL: srv.URL})
		}
	}
	var servers []*server
	for id := uint64(1); id <= 3; id++ {
		servers = append(servers, httpServer(t, id, trs[id], boot[:3], small))
	}
	leader(t, servers)
	for i := 0; i < 12; i++ {
		if _, err := servers[i%3].r.Create(fmt.Sprintf("/k%02d", i), nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := servers[0].r.AddMember(context.Background(), boot[3]); err != nil {
		t.Fatal(err)
	}
	joined := httpServer(t, 4, trs[4], nil, func(c *Config) { small(c); c.Join = boot })
	eventually(t, func() error { // brought up to date by a snapshot
		if rev, _ := joined.st.Revision(); rev != 12 || len(joined.r.Members()) != 4 {
			return fmt.Errorf("joined at revision %d with %v", rev, joined.r.Members())
		}
		return nil
	})
	if kv, err := joined.r.Get("/k11"); err != nil || kv.ModRevision != 12 {
		t.Fatalf("get on the joined server = %+v %v", kv, err)
	}
}

type recorder struct {
	mu          sync.Mutex
	steps       int
	unreachable []uint64
	snaps       []bool
}

func (r *recorder) Step(context.Context, *pb.Message) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.steps++
	return nil
}

func (r *recorder) ReportUnreachable(id uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.unreachable = append(r.unreachable, id)
}

func (r *recorder) ReportSnapshot(_ uint64, failed bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.snaps = append(r.snaps, failed)
}

func msg(to uint64, typ pb.MessageType) *pb.Message {
	return &pb.Message{To: &to, Type: &typ}
}

func TestHTTPServe(t *testing.T) {
	tr := NewHTTP(1, http.DefaultClient, nil)
	srv := httptest.NewServer(tr)
	defer srv.Close()
	post := func(body []byte) int {
		resp, err := http.Post(srv.URL, "application/x-sax-raft", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	good, _ := encode([]*pb.Message{msg(1, pb.MsgHeartbeat), msg(1, pb.MsgApp)})
	if code := post(good); code != http.StatusServiceUnavailable {
		t.Fatalf("before a receiver: %d", code)
	}
	rec := &recorder{}
	tr.SetReceiver(rec)
	if code := post(good); code != http.StatusNoContent || rec.steps != 2 {
		t.Fatalf("post = %d, steps %d", code, rec.steps)
	}
	wrong, _ := encode([]*pb.Message{msg(2, pb.MsgApp)})
	for name, body := range map[string][]byte{"other server's": wrong, "garbage": {0x05, 1, 2}, "huge": {0xff, 0xff, 0xff, 0xff, 0x0f}} {
		if code := post(body); code != http.StatusBadRequest {
			t.Fatalf("%s: %d", name, code)
		}
	}
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET = %d", resp.StatusCode)
	}
	tr.SetCluster("c1")
	if code := post(good); code != http.StatusForbidden {
		t.Fatalf("no cluster: %d", code)
	}
	req, _ := http.NewRequest(http.MethodPost, srv.URL, bytes.NewReader(good))
	req.Header.Set(ClusterHeader, "c1")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("the right cluster: %d", resp.StatusCode)
	}
}

func TestHTTPUnreachable(t *testing.T) {
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	tr := NewHTTP(1, http.DefaultClient, nil)
	rec := &recorder{}
	tr.SetReceiver(rec)
	tr.SetPeers(map[uint64]Member{1: {ID: 1, URL: "http://self"}, 2: {ID: 2, URL: down.URL}})
	defer tr.Close()
	tr.Send([]*pb.Message{msg(2, pb.MsgApp), msg(2, pb.MsgSnap), msg(3, pb.MsgApp)})
	eventually(t, func() error {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		if len(rec.unreachable) < 2 || len(rec.snaps) != 1 || !rec.snaps[0] {
			return fmt.Errorf("unreachable %v, snapshots %v", rec.unreachable, rec.snaps)
		}
		return nil
	})
	tr.SetPeers(map[uint64]Member{2: {ID: 2, URL: down.URL + "/moved"}})
	tr.mu.Lock()
	url := tr.peers[2].url
	tr.mu.Unlock()
	if url != down.URL+"/moved"+RaftPath {
		t.Fatalf("peer URL = %s", url)
	}
}
