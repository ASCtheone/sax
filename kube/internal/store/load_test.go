package store_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/asc/sax/kube/internal/store"
	"github.com/asc/sax/kube/internal/store/storetest"
)

// TestLoad drives one store as the conformance suite does; SAXK_LOAD=full
// for the full load, with -v for its numbers.
func TestLoad(t *testing.T) {
	c := storetest.TestConfig(t)
	s, err := store.Open(filepath.Join(t.TempDir(), "k.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	res, err := storetest.Run(context.Background(), s, c)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("single server: %v", res)
	if res.Writes == 0 || res.Missed > 0 || res.WriteErrors > 0 {
		t.Fatalf("load: %v", res)
	}
}
