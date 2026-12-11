package containers

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/errs"
	"github.com/asc/sax/engine/ports"
)

func TestPsFilters(t *testing.T) {
	rt := newFakeRuntime()
	m, s := newTestManager(t, rt)
	ctx := context.Background()
	clock := time.Unix(1000, 0)
	m.now = func() time.Time { clock = clock.Add(time.Second); return clock }
	create(t, m, "a", container.Config{Image: "web"}, container.HostConfig{})
	create(t, m, "b", container.Config{Image: "db"}, container.HostConfig{
		Mounts:       []mount.Mount{{Type: mount.TypeVolume, Source: "data", Target: "/data"}},
		PortBindings: network.PortMap{network.MustParsePort("90/tcp"): {{HostPort: "9000"}}}})
	c := create(t, m, "c", container.Config{Image: "alpine"}, container.HostConfig{})
	if _, err := s.Update(c, func(r Record) Record {
		r.Ports = []ports.Mapping{{Proto: "tcp", HostPort: 8080, ContainerPort: 80}}
		return r
	}); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		f    map[string][]string
		want string
	}{
		{map[string][]string{"ancestor": {"web"}}, "a"},
		{map[string][]string{"ancestor": {"db"}}, "b"},
		{map[string][]string{"ancestor": {"web", "db"}}, "a,b"},
		{map[string][]string{"ancestor": {"missing"}}, ""},
		{map[string][]string{"volume": {"data"}}, "b"},
		{map[string][]string{"volume": {"/data"}}, "b"},
		{map[string][]string{"network": {"bridge"}}, "a,b,c"},
		{map[string][]string{"before": {"c"}}, "a,b"},
		{map[string][]string{"since": {"a"}}, "b,c"},
		{map[string][]string{"publish": {"80"}}, "c"},
		{map[string][]string{"publish": {"8080"}}, ""}, // the container port counts, as in dockerd
		{map[string][]string{"publish": {"1-85/tcp"}}, "c"},
		{map[string][]string{"publish": {"80/udp"}}, ""},
		{map[string][]string{"publish": {"90"}}, "b"}, // -p on a stopped container
		{map[string][]string{"expose": {"443"}}, "a"},
		{map[string][]string{"is-task": {"true"}}, ""},
		{map[string][]string{"is-task": {"false"}, "isolation": {"default"}}, "a,b,c"},
	}
	for _, c := range cases {
		l, err := m.ListContainers(ctx, api.ContainerListOptions{All: true, Filters: c.f})
		if err != nil {
			t.Fatalf("%v: %v", c.f, err)
		}
		var names []string
		for _, x := range l {
			names = append(names, strings.TrimPrefix(x.Names[0], "/"))
		}
		slices.Sort(names)
		if got := strings.Join(names, ","); got != c.want {
			t.Errorf("filter %v = %s, want %s", c.f, got, c.want)
		}
	}
	for _, bad := range []map[string][]string{{"before": {"nope"}}, {"exited": {"x"}}, {"is-task": {"maybe"}}, {"publish": {"x"}}} {
		if _, err := m.ListContainers(ctx, api.ContainerListOptions{Filters: bad}); errs.Status(err) != 400 && !errs.IsNotFound(err) {
			t.Errorf("%v: %v", bad, err)
		}
	}
}
