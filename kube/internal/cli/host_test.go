package cli

import (
	"os"
	"path/filepath"
	"testing"
)

// The sax-k package's units are init's, for the packaged binary.
func TestPackagedUnits(t *testing.T) {
	h := &Host{EtcDir: "/etc/sax/k", Executable: "/usr/libexec/sax/sax-k"}
	for command, description := range map[string]string{"server": serverDescription, "agent": agentDescription} {
		path := filepath.Join("..", "..", "..", "packaging", "linux", "sax-k-"+command+".service")
		want := h.unitText(command, description)
		if os.Getenv("SAX_K_WRITE_UNITS") != "" {
			if err := os.WriteFile(path, []byte(want), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Errorf("%s differs from init's unit (SAX_K_WRITE_UNITS=1 go test -run PackagedUnits writes it):\n%s", path, want)
		}
	}
}
