package containerd

import (
	"sync"

	"github.com/containerd/containerd/v2/core/remotes/docker"
	"github.com/moby/moby/api/types/jsonstream"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// pushProgress turns containerd's push tracker into docker push lines:
// "Preparing", "Pushing" (bytes), "Pushed" / "Layer already exists".
type pushProgress struct {
	mu     sync.Mutex
	send   func(jsonstream.Message)
	layers []pushLayer
	index  map[string]int // tracker key -> layers index
}

type pushLayer struct {
	id, key string
	size    int64
	done    bool
}

func newPushProgress(send func(jsonstream.Message)) *pushProgress {
	return &pushProgress{send: send, index: map[string]int{}}
}

func (p *pushProgress) layer(d ocispec.Descriptor, key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.index[key]; ok {
		return
	}
	p.index[key] = len(p.layers)
	l := pushLayer{id: shortID(d.Digest.String()), key: key, size: d.Size}
	p.layers = append(p.layers, l)
	p.send(jsonstream.Message{Status: "Preparing", ID: l.id})
}

func (p *pushProgress) update(t docker.StatusTracker) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.layers {
		l := &p.layers[i]
		if l.done {
			continue
		}
		st, err := t.GetStatus(l.key)
		if err != nil {
			continue
		}
		switch {
		case st.Exists:
			l.done = true
			p.send(jsonstream.Message{Status: "Layer already exists", ID: l.id})
		case st.Committed:
			l.done = true
			p.send(jsonstream.Message{Status: "Pushed", ID: l.id})
		case st.Offset > 0:
			total := st.Total
			if total == 0 {
				total = l.size
			}
			p.send(jsonstream.Message{Status: "Pushing", ID: l.id,
				Progress: &jsonstream.Progress{Current: st.Offset, Total: total}})
		}
	}
}

// finish reports layers the tracker never marked (pushed by a mount or
// between polls).
func (p *pushProgress) finish() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.layers {
		if !p.layers[i].done {
			p.layers[i].done = true
			p.send(jsonstream.Message{Status: "Pushed", ID: p.layers[i].id})
		}
	}
}
