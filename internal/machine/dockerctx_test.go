package machine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestDockerContexts(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"auths":{"ghcr.io":{"auth":"x"}},"credsStore":"osxkeychain"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c := DockerContext{Name: "sax", Description: "sax machine default", Host: "unix:///h/.sax/machines/default/docker.sock"}
	if err := WriteDockerContext(dir, c); err != nil {
		t.Fatal(err)
	}
	// the docker CLI's layout: meta/<sha256 of the name>/meta.json
	if _, err := os.Stat(filepath.Join(dir, "contexts/meta", saxDigest, "meta.json")); err != nil {
		t.Fatal(err)
	}
	list, err := ListDockerContexts(dir)
	if err != nil || len(list) != 1 || list[0] != c {
		t.Fatalf("list = %+v %v", list, err)
	}
	if err := UseDockerContext(dir, "sax"); err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	raw, _ := os.ReadFile(filepath.Join(dir, "config.json"))
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["currentContext"] != "sax" || cfg["credsStore"] != "osxkeychain" || cfg["auths"] == nil {
		t.Fatalf("config = %v", cfg)
	}
	if fi, _ := os.Stat(filepath.Join(dir, "config.json")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("config mode %v", fi.Mode())
	}
	if err := RemoveDockerContext(dir, "sax"); err != nil {
		t.Fatal(err)
	}
	if cur, _ := CurrentDockerContext(dir); cur != "" {
		t.Fatalf("current after rm = %q", cur)
	}
	if list, _ := ListDockerContexts(dir); len(list) != 0 {
		t.Fatalf("list after rm = %+v", list)
	}
	if err := RemoveDockerContext(dir, "sax"); err != nil {
		t.Fatalf("removing twice: %v", err)
	}
}

// saxDigest is the hex sha256 of "sax", as the docker CLI names its dir.
const saxDigest = "3bc51e82665dffc5d0e24586f43885760f0637fbf6f1d7df7aa599773a8f9ab1"

func TestDockerContextDirMatchesCLI(t *testing.T) {
	if got := filepath.Base(contextDir("/x", "sax")); got != saxDigest {
		t.Fatalf("dir %q", got)
	}
}

func TestContextName(t *testing.T) {
	if ContextName("default") != "sax" || ContextName("dev") != "sax-dev" {
		t.Fatal(ContextName("dev"))
	}
}

func TestUseDockerContextNoConfig(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fresh")
	if err := UseDockerContext(dir, "sax"); err != nil {
		t.Fatal(err)
	}
	if cur, _ := CurrentDockerContext(dir); cur != "sax" {
		t.Fatalf("current = %q", cur)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := UseDockerContext(dir, "sax"); err == nil {
		t.Fatal("a broken config.json was overwritten")
	}
}
