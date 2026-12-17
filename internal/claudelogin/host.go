package claudelogin

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// DefaultHost is this machine: the macOS Keychain where there is one,
// files under $HOME elsewhere.
func DefaultHost() Host {
	home, _ := os.UserHomeDir()
	h := Host{Getenv: os.Getenv, ReadFile: os.ReadFile, Home: home, Now: time.Now,
		Keychain: func(string) ([]byte, error) { return nil, errors.New("no keychain") }}
	h.Store = func(token string) error { return writeTokenFile(home, token) }
	if runtime.GOOS == "darwin" {
		h.Keychain = keychainRead
		h.Store = keychainStore
	}
	return h
}

// Forget deletes a saved token; it is no error when there is none.
func Forget() error {
	home, _ := os.UserHomeDir()
	if err := os.Remove(filepath.Join(home, tokenFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if runtime.GOOS != "darwin" {
		return nil
	}
	out, err := exec.Command("security", "delete-generic-password", "-s", SaxService).CombinedOutput()
	if err != nil && !strings.Contains(string(out), "could not be found") {
		return fmt.Errorf("delete the Keychain item: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

func keychainRead(service string) ([]byte, error) {
	return exec.Command("security", "find-generic-password", "-s", service, "-w").Output()
}

// keychainStore saves token with security's interactive mode, so it goes
// over stdin and never into a process's arguments. Save has checked it
// holds no quotes or spaces.
func keychainStore(token string) error { return keychainStoreAs("sax", token) }

func keychainStoreAs(account, token string) error {
	cmd := exec.Command("security", "-i")
	cmd.Stdin = strings.NewReader(fmt.Sprintf("add-generic-password -U -s %s -a %s -w %s\n", SaxService, account, token))
	out, err := cmd.CombinedOutput()
	if err != nil || strings.Contains(string(out), "error") {
		return fmt.Errorf("Keychain: %s", strings.TrimSpace(strings.ReplaceAll(string(out), token, "…")))
	}
	return nil
}

func writeTokenFile(home, token string) error {
	p := filepath.Join(home, tokenFile)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, []byte(token+"\n"), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}
