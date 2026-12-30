package replica

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	pb "go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"
)

// RaftPath is where a server takes Raft messages from its peers.
const RaftPath = "/sax/v1/raft"

// ClusterHeader names the cluster a Raft message is for: a server takes
// none from another cluster's (one restored from a backup starts a new
// cluster, which its old peers are not in).
const ClusterHeader = "X-Sax-Cluster"

const (
	peerQueue     = 4096
	batchMax      = 64
	sendTimeout   = 5 * time.Second
	snapTimeout   = 5 * time.Minute
	maxMessage    = 1 << 30 // a snapshot carries the whole store
	maxBatchBytes = 64 << 20
)

// Receiver is what the transport hands incoming messages and send
// outcomes to: a Replica.
type Receiver interface {
	Step(ctx context.Context, m *pb.Message) error
	ReportUnreachable(id uint64)
	ReportSnapshot(id uint64, failed bool)
}

// HTTP sends Raft messages to peers as POSTs to their RaftPath, over a
// client the caller sets up (mutual TLS between servers), and serves
// theirs.
type HTTP struct {
	self   uint64
	client *http.Client
	logf   func(string, ...any)

	mu      sync.Mutex
	recv    Receiver
	peers   map[uint64]*peer
	cluster string
}

type peer struct {
	id   uint64
	url  string
	q    chan *pb.Message
	stop chan struct{}
}

// NewHTTP is server self's transport.
func NewHTTP(self uint64, client *http.Client, logf func(string, ...any)) *HTTP {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &HTTP{self: self, client: client, logf: logf, peers: map[uint64]*peer{}}
}

// SetCluster names the cluster: messages carry it, and messages that do
// not are refused.
func (h *HTTP) SetCluster(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cluster = id
}

func (h *HTTP) clusterID() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cluster
}

// SetReceiver is where messages go; until set, incoming ones are refused.
func (h *HTTP) SetReceiver(r Receiver) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recv = r
}

func (h *HTTP) receiver() Receiver {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.recv
}

// SetPeers starts sending to new members and stops for removed ones.
func (h *HTTP) SetPeers(members map[uint64]Member) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, p := range h.peers {
		if m, ok := members[id]; !ok || m.URL != p.url {
			close(p.stop)
			delete(h.peers, id)
		}
	}
	for id, m := range members {
		if _, ok := h.peers[id]; ok || id == h.self {
			continue
		}
		p := &peer{id: id, url: strings.TrimSuffix(m.URL, "/") + RaftPath,
			q: make(chan *pb.Message, peerQueue), stop: make(chan struct{})}
		h.peers[id] = p
		go h.run(p)
	}
}

// Close stops sending.
func (h *HTTP) Close() { h.SetPeers(nil) }

// Send queues messages; a full queue (an unreachable peer) drops them,
// and Raft resends.
func (h *HTTP) Send(msgs []*pb.Message) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, m := range msgs {
		p, ok := h.peers[m.GetTo()]
		if !ok {
			continue
		}
		select {
		case p.q <- m:
		default:
			if h.recv != nil {
				h.recv.ReportUnreachable(p.id)
			}
		}
	}
}

func (h *HTTP) run(p *peer) {
	for {
		var m *pb.Message
		select {
		case m = <-p.q:
		case <-p.stop:
			return
		}
		if m.GetType() == pb.MsgSnap {
			h.sendSnapshot(p, m)
			continue
		}
		batch := []*pb.Message{m}
	fill:
		for len(batch) < batchMax {
			select {
			case m := <-p.q:
				if m.GetType() == pb.MsgSnap {
					h.post(p, batch, sendTimeout)
					h.sendSnapshot(p, m)
					batch = nil
					break fill
				}
				batch = append(batch, m)
			default:
				break fill
			}
		}
		if len(batch) > 0 {
			h.post(p, batch, sendTimeout)
		}
	}
}

func (h *HTTP) sendSnapshot(p *peer, m *pb.Message) {
	err := h.post(p, []*pb.Message{m}, snapTimeout)
	if r := h.receiver(); r != nil {
		r.ReportSnapshot(p.id, err != nil)
	}
}

func (h *HTTP) post(p *peer, msgs []*pb.Message, timeout time.Duration) error {
	body, err := encode(msgs)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-sax-raft")
	if c := h.clusterID(); c != "" {
		req.Header.Set(ClusterHeader, c)
	}
	resp, err := h.client.Do(req)
	if err == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			err = fmt.Errorf("%s", resp.Status)
		}
	}
	if err != nil {
		h.logf("raft: send to %d: %v", p.id, err)
		if r := h.receiver(); r != nil {
			r.ReportUnreachable(p.id)
		}
	}
	return err
}

// encode is messages, each a uvarint length then the message.
func encode(msgs []*pb.Message) ([]byte, error) {
	var b bytes.Buffer
	for _, m := range msgs {
		v, err := proto.Marshal(m)
		if err != nil {
			return nil, err
		}
		b.Write(binary.AppendUvarint(nil, uint64(len(v))))
		b.Write(v)
	}
	return b.Bytes(), nil
}

func decode(r io.Reader) ([]*pb.Message, error) {
	br := bufio.NewReader(io.LimitReader(r, maxMessage+maxBatchBytes))
	var msgs []*pb.Message
	for {
		n, err := binary.ReadUvarint(br)
		if err == io.EOF {
			return msgs, nil
		}
		if err != nil {
			return nil, err
		}
		if n > maxMessage {
			return nil, fmt.Errorf("message of %d bytes", n)
		}
		v := make([]byte, n)
		if _, err := io.ReadFull(br, v); err != nil {
			return nil, err
		}
		m := &pb.Message{}
		if err := proto.Unmarshal(v, m); err != nil {
			return nil, err
		}
		msgs = append(msgs, m)
	}
}

// ServeHTTP takes a POST of messages for this server. Authenticating the
// peer is the caller's.
func (h *HTTP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if c := h.clusterID(); c != "" && r.Header.Get(ClusterHeader) != c {
		http.Error(w, "a server of another cluster", http.StatusForbidden)
		return
	}
	recv := h.receiver()
	if recv == nil {
		http.Error(w, "raft is not running", http.StatusServiceUnavailable)
		return
	}
	msgs, err := decode(r.Body)
	if err != nil {
		http.Error(w, "bad raft messages: "+err.Error(), http.StatusBadRequest)
		return
	}
	for _, m := range msgs {
		if m.GetTo() != h.self {
			http.Error(w, fmt.Sprintf("message for %d, this is %d", m.GetTo(), h.self), http.StatusBadRequest)
			return
		}
	}
	for _, m := range msgs {
		if err := recv.Step(r.Context(), m); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}
