package containerd

import (
	"strings"
	"sync"

	"github.com/containerd/containerd/v2/core/content"
	"github.com/containerd/containerd/v2/core/images"
	"github.com/moby/moby/api/types/jsonstream"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// pullProgress turns containerd fetch activity into Docker's pull messages:
// "Pulling fs layer", "Downloading" (with bytes), "Download complete",
// "Pull complete". Layers are identified by the first 12 hex digits.
type pullProgress struct {
	mu     sync.Mutex
	send   func(jsonstream.Message)
	layers []string         // short ids in fetch order
	state  map[string]int   // short id -> stage
	total  map[string]int64 // short id -> size
}

const (
	stageWaiting = iota
	stageDownloading
	stageDownloaded
)

func newPullProgress(send func(jsonstream.Message)) *pullProgress {
	return &pullProgress{send: send, state: map[string]int{}, total: map[string]int64{}}
}

func shortID(dgst string) string {
	hex := strings.TrimPrefix(dgst, "sha256:")
	if len(hex) > 12 {
		return hex[:12]
	}
	return hex
}

// layer registers a layer the moment the fetcher discovers it.
func (p *pullProgress) layer(desc ocispec.Descriptor) {
	if !images.IsLayerType(desc.MediaType) {
		return
	}
	id := shortID(desc.Digest.String())
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.state[id]; ok {
		return
	}
	p.layers = append(p.layers, id)
	p.state[id] = stageWaiting
	p.total[id] = desc.Size
	p.send(jsonstream.Message{Status: "Pulling fs layer", ID: id})
}

// update reports active downloads; layers no longer active are complete.
func (p *pullProgress) update(active []content.Status) {
	p.mu.Lock()
	defer p.mu.Unlock()
	seen := map[string]bool{}
	for _, st := range active {
		_, dgst, ok := strings.Cut(st.Ref, "layer-")
		if !ok {
			continue
		}
		id := shortID(dgst)
		if _, tracked := p.state[id]; !tracked {
			continue
		}
		seen[id] = true
		p.state[id] = stageDownloading
		total := st.Total
		if total == 0 {
			total = p.total[id]
		}
		p.send(jsonstream.Message{Status: "Downloading", ID: id,
			Progress: &jsonstream.Progress{Current: st.Offset, Total: total}})
	}
	for _, id := range p.layers {
		if p.state[id] == stageDownloading && !seen[id] {
			p.state[id] = stageDownloaded
			p.send(jsonstream.Message{Status: "Download complete", ID: id})
		}
	}
}

// finish marks every layer pulled (fetched and unpacked).
func (p *pullProgress) finish(existing map[string]bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, id := range p.layers {
		if existing[id] {
			p.send(jsonstream.Message{Status: "Already exists", ID: id})
			continue
		}
		if p.state[id] != stageDownloaded {
			p.send(jsonstream.Message{Status: "Download complete", ID: id})
		}
		p.send(jsonstream.Message{Status: "Pull complete", ID: id})
	}
}
