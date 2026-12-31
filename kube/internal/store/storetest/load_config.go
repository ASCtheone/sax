package storetest

import (
	"os"
	"testing"
	"time"
)

// LoadEnv is the environment variable that turns a load test into the
// full one: SAXK_LOAD=full.
const LoadEnv = "SAXK_LOAD"

// TestConfig is the load a test drives: a small one by default, so that
// the test suite stays quick; with SAXK_LOAD=full the conformance
// suite's (200 watchers, 50 writers); with SAXK_LOAD=heavy 300 writers.
// It skips the test in -short.
func TestConfig(t testing.TB) Config {
	t.Helper()
	if testing.Short() {
		t.Skip("load test: not in -short")
	}
	switch os.Getenv(LoadEnv) {
	case "full":
		return Config{Writers: 50, Watchers: 200, Readers: 20, Namespaces: 20, Duration: 10 * time.Second}
	case "heavy": // the suite with 10 parallel processes
		return Config{Writers: 300, Watchers: 200, Readers: 50, Namespaces: 20, Duration: 10 * time.Second}
	}
	return Config{Writers: 8, Watchers: 30, Readers: 4, Namespaces: 5, Keys: 5, ValueSize: 256, Duration: time.Second}
}
