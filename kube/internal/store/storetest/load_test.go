package storetest

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asc/sax/kube/internal/store"
)

func TestRun(t *testing.T) {
	s, err := store.Open(filepath.Join(t.TempDir(), "k.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c := Config{Writers: 3, Watchers: 6, Readers: 2, Namespaces: 2, Keys: 2, Duration: 200 * time.Millisecond}
	res, err := Run(context.Background(), s, c)
	if err != nil {
		t.Fatal(err)
	}
	if res.Writes == 0 || res.Missed != 0 || res.Event.N == 0 || res.Read.N == 0 {
		t.Fatalf("load: %v", res)
	}
	if !strings.Contains(res.String(), "throughput=") {
		t.Fatalf("String = %s", res)
	}
}

func TestPercentiles(t *testing.T) {
	if p := percentiles(nil); p.N != 0 {
		t.Fatalf("empty = %+v", p)
	}
	d := []time.Duration{3, 1, 2, 4}
	if p := percentiles(d); p.P50 != 2 || p.Max != 4 || p.N != 4 {
		t.Fatalf("percentiles = %+v", p)
	}
	if !startedAt(nil).IsZero() {
		t.Fatal("a short value has a start time")
	}
}

func TestConfigSkipsShort(t *testing.T) {
	if testing.Short() {
		t.Run("short", func(t *testing.T) {
			TestConfig(t)
			t.Fatal("not skipped")
		})
		return
	}
	if c := TestConfig(t); c.Writers == 0 {
		t.Fatalf("config = %+v", c)
	}
}
