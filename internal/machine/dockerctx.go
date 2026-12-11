package machine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// The docker CLI keeps contexts in <config>/contexts/meta/<sha256(name)>/
// meta.json and the current one in <config>/config.json "currentContext".
// sax writes them itself, so a context exists without the docker CLI.

// DockerContext is a docker CLI context.
type DockerContext struct {
	Name        string
	Description string
	Host        string // docker endpoint, e.g. unix:///.../docker.sock
}

type contextMeta struct {
	Name      string                     `json:"Name"`
	Metadata  map[string]any             `json:"Metadata"`
	Endpoints map[string]contextEndpoint `json:"Endpoints"`
}

type contextEndpoint struct {
	Host          string `json:"Host"`
	SkipTLSVerify bool   `json:"SkipTLSVerify"`
}

// ContextName is the docker context of a machine: "sax", or "sax-<name>".
func ContextName(machine string) string {
	if machine == DefaultName {
		return "sax"
	}
	return "sax-" + machine
}

// DockerConfigDir is $DOCKER_CONFIG, else ~/.docker.
func DockerConfigDir() (string, error) {
	if d := os.Getenv("DOCKER_CONFIG"); d != "" {
		return d, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".docker"), nil
}

func contextDir(cfgDir, name string) string {
	sum := sha256.Sum256([]byte(name))
	return filepath.Join(cfgDir, "contexts", "meta", hex.EncodeToString(sum[:]))
}

// WriteDockerContext creates or replaces the context c.
func WriteDockerContext(cfgDir string, c DockerContext) error {
	dir := contextDir(cfgDir, c.Name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("context dir: %w", err)
	}
	meta := contextMeta{Name: c.Name, Metadata: map[string]any{"Description": c.Description},
		Endpoints: map[string]contextEndpoint{"docker": {Host: c.Host}}}
	b, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	return writeFileMode(filepath.Join(dir, "meta.json"), b, 0o644)
}

// RemoveDockerContext deletes the context name; a missing one is fine.
// If it was current, the CLI falls back to its default context.
func RemoveDockerContext(cfgDir, name string) error {
	if cur, _ := CurrentDockerContext(cfgDir); cur == name {
		if err := UseDockerContext(cfgDir, ""); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(contextDir(cfgDir, name)); err != nil {
		return fmt.Errorf("remove context %s: %w", name, err)
	}
	return nil
}

// ListDockerContexts reads every context's name and docker host.
func ListDockerContexts(cfgDir string) ([]DockerContext, error) {
	metaDir := filepath.Join(cfgDir, "contexts", "meta")
	entries, err := os.ReadDir(metaDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []DockerContext
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(metaDir, e.Name(), "meta.json"))
		if err != nil {
			continue
		}
		var m contextMeta
		if json.Unmarshal(b, &m) != nil || m.Name == "" {
			continue
		}
		desc, _ := m.Metadata["Description"].(string)
		out = append(out, DockerContext{Name: m.Name, Description: desc, Host: m.Endpoints["docker"].Host})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// CurrentDockerContext is config.json's currentContext ("" = default).
func CurrentDockerContext(cfgDir string) (string, error) {
	cfg, err := readDockerConfig(cfgDir)
	if err != nil {
		return "", err
	}
	s, _ := cfg["currentContext"].(string)
	return s, nil
}

// UseDockerContext sets currentContext, keeping the rest of config.json
// (auths, credential helpers...); "" or "default" removes it.
func UseDockerContext(cfgDir, name string) error {
	cfg, err := readDockerConfig(cfgDir)
	if err != nil {
		return err
	}
	next := make(map[string]any, len(cfg)+1)
	for k, v := range cfg {
		next[k] = v
	}
	if name == "" || name == "default" {
		delete(next, "currentContext")
	} else {
		next["currentContext"] = name
	}
	b, err := json.MarshalIndent(next, "", "\t")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		return err
	}
	return writeFileMode(filepath.Join(cfgDir, "config.json"), b, 0o600)
}

func readDockerConfig(cfgDir string) (map[string]any, error) {
	b, err := os.ReadFile(filepath.Join(cfgDir, "config.json"))
	if errors.Is(err, os.ErrNotExist) {
		return map[string]any{}, nil
	}
	if err != nil {
		return nil, err
	}
	cfg := map[string]any{}
	if len(b) > 0 {
		if err := json.Unmarshal(b, &cfg); err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Join(cfgDir, "config.json"), err)
		}
	}
	return cfg, nil
}

// writeFileMode writes path atomically with the given permissions.
func writeFileMode(path string, b []byte, mode os.FileMode) error {
	if err := writeFileAtomic(path, b); err != nil {
		return err
	}
	return os.Chmod(path, mode)
}
