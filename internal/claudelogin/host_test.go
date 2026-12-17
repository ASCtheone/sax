package claudelogin

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeSecurity puts a security command on PATH that keeps one item in
// dir: find prints it, -i reads the add command from stdin.
func fakeSecurity(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("a shell script stands in for security")
	}
	dir := t.TempDir()
	script := `#!/bin/sh
d="` + dir + `"
case "$1" in
find-generic-password) [ -f "$d/$3" ] || { echo "could not be found" >&2; exit 44; }; cat "$d/$3" ;;
-i) read -r cmd; echo "$cmd" > "$d/cmd"; set -- $cmd; [ "$6" = "fail" ] && { echo "error: denied $8"; exit 0; }; printf '%s\n' "$8" > "$d/$4" ;;
delete-generic-password) [ -f "$d/$3" ] || { echo "The specified item could not be found in the keychain." >&2; exit 44; }; rm "$d/$3" ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "security"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

func TestKeychainStoreAndRead(t *testing.T) {
	dir := fakeSecurity(t)
	if err := keychainStore("sk-ant-oat01-abc"); err != nil {
		t.Fatal(err)
	}
	cmd, _ := os.ReadFile(filepath.Join(dir, "cmd"))
	if !strings.HasPrefix(string(cmd), "add-generic-password -U -s "+SaxService) {
		t.Fatalf("command %q", cmd)
	}
	b, err := keychainRead(SaxService)
	if err != nil || strings.TrimSpace(string(b)) != "sk-ant-oat01-abc" {
		t.Fatalf("read %q %v", b, err)
	}
	if _, err := keychainRead("missing"); err == nil {
		t.Fatal("a missing item read")
	}
}

func TestKeychainStoreErrorHidesToken(t *testing.T) {
	fakeSecurity(t)
	// the fake fails when the account is "fail" and echoes the token
	err := keychainStoreAs("fail", "sk-ant-oat01-secret")
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("err = %v", err)
	}
}

func TestForget(t *testing.T) {
	dir := fakeSecurity(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := writeTokenFile(home, "tok"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, SaxService), []byte("tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Forget(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, tokenFile)); !os.IsNotExist(err) {
		t.Fatal("the token file is still there")
	}
	if runtime.GOOS == "darwin" {
		if _, err := os.Stat(filepath.Join(dir, SaxService)); !os.IsNotExist(err) {
			t.Fatal("the Keychain item is still there")
		}
	}
	if err := Forget(); err != nil {
		t.Fatalf("forgetting nothing: %v", err)
	}
}
