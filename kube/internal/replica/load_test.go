package replica

import (
	"context"
	"testing"
	"time"

	"github.com/asc/sax/kube/internal/store/storetest"
)

// TestLoad drives a 3-server cluster's leader, then a follower, as the
// conformance suite does; SAXK_LOAD=full for the full load, with -v for
// its numbers. The servers tick at the default 100ms, as in production,
// and the leader must hold: an election under load is a lost quorum.
func TestLoad(t *testing.T) {
	c := storetest.TestConfig(t)
	_, servers := cluster(t, 3, func(cfg *Config) {
		cfg.Tick, cfg.Timeout = 100*time.Millisecond, 7*time.Second
	})
	lead := leader(t, servers)
	var follower *server
	for _, s := range servers {
		if s != lead {
			follower = s
		}
	}
	changes := watchLeader(t, servers)
	for _, at := range []struct {
		name string
		s    *server
	}{{"leader", lead}, {"follower", follower}} {
		res, err := storetest.Run(context.Background(), at.s.r, c)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("3 servers, on the %s: %v", at.name, res)
		if res.Writes == 0 || res.Missed > 0 || res.WriteErrors > 0 {
			t.Fatalf("load on the %s: %v", at.name, res)
		}
	}
	if n := changes(); n > 0 {
		t.Fatalf("the leader changed %d times under load", n)
	}
}

// watchLeader counts the times a server's leader changes, until the
// returned function is called.
func watchLeader(t *testing.T, servers []*server) func() int {
	stop, done := make(chan struct{}), make(chan int)
	go func() {
		seen := map[uint64]uint64{}
		for _, s := range servers {
			seen[s.id] = s.r.Leader()
		}
		n := 0
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				done <- n
				return
			case <-tick.C:
			}
			for _, s := range servers {
				if l := s.r.Leader(); l != seen[s.id] {
					t.Logf("server %d: leader %d -> %d", s.id, seen[s.id], l)
					seen[s.id] = l
					n++
				}
			}
		}
	}()
	return func() int {
		close(stop)
		return <-done
	}
}
