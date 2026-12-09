// Package host reports facts about the machine the engine runs on.
package host

import (
	"bufio"
	"io"
	"os"
	"runtime"
	"strings"

	"github.com/asc/sax/engine/api"
)

// Real reads facts from the running system.
type Real struct{}

// Facts implements api.Host.
func (Real) Facts() api.HostFacts {
	name, _ := os.Hostname()
	f := api.HostFacts{Hostname: name, GOARCH: runtime.GOARCH, Arch: runtime.GOARCH, NCPU: runtime.NumCPU()}
	if rf, err := os.Open("/etc/os-release"); err == nil {
		f.OperatingSystem, f.OSVersion = parseOSRelease(rf)
		rf.Close()
	}
	return platformFacts(f)
}

// parseOSRelease returns PRETTY_NAME (or NAME) and VERSION_ID.
func parseOSRelease(r io.Reader) (name, version string) {
	vals := map[string]string{}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		k, v, ok := strings.Cut(strings.TrimSpace(sc.Text()), "=")
		if !ok || strings.HasPrefix(k, "#") {
			continue
		}
		vals[k] = strings.Trim(v, `"'`)
	}
	name = vals["PRETTY_NAME"]
	if name == "" {
		name = vals["NAME"]
	}
	return name, vals["VERSION_ID"]
}
