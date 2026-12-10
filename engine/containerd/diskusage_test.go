package containerd

import (
	"testing"
	"time"

	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"

	"github.com/asc/sax/engine/api"
)

func TestSharedSizes(t *testing.T) {
	got := sharedSizes(map[string]map[string]int64{
		"a": {"blob:base": 100, "layer:base": 300, "blob:a": 5},
		"b": {"blob:base": 100, "layer:base": 300, "blob:b": 7},
		"c": {"blob:c": 9},
	})
	if got["a"] != 400 || got["b"] != 400 || got["c"] != 0 || len(got) != 3 {
		t.Fatalf("shared = %v", got)
	}
}

func TestPruneSelects(t *testing.T) {
	old := time.Unix(1000, 0)
	cfg := &dockerspec.DockerOCIImage{}
	cfg.Created = &old
	cfg.Config.Labels = map[string]string{"keep": "yes", "team": "a"}
	g := imageGroup{Created: 5000}
	for _, c := range []struct {
		o    api.PruneOptions
		cfg  *dockerspec.DockerOCIImage
		want bool
	}{
		{api.PruneOptions{}, cfg, true},
		{api.PruneOptions{Until: time.Unix(2000, 0)}, cfg, true},
		{api.PruneOptions{Until: time.Unix(500, 0)}, cfg, false},
		{api.PruneOptions{Until: time.Unix(2000, 0)}, nil, false}, // record time 5000
		{api.PruneOptions{Labels: []string{"team=a"}}, cfg, true},
		{api.PruneOptions{Labels: []string{"team=b"}}, cfg, false},
		{api.PruneOptions{NotWith: []string{"keep"}}, cfg, false},
		{api.PruneOptions{NotWith: []string{"other"}}, cfg, true},
	} {
		if got := pruneSelects(c.o, g, c.cfg); got != c.want {
			t.Errorf("%+v = %v", c.o, got)
		}
	}
}
