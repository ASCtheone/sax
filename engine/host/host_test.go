package host

import (
	"strings"
	"testing"
)

func TestParseOSRelease(t *testing.T) {
	in := `NAME="Alpine Linux"
ID=alpine
VERSION_ID=3.25.0
PRETTY_NAME="Alpine Linux v3.25"
# comment
BROKEN
`
	name, version := parseOSRelease(strings.NewReader(in))
	if name != "Alpine Linux v3.25" || version != "3.25.0" {
		t.Fatalf("parseOSRelease = %q %q", name, version)
	}
	name, version = parseOSRelease(strings.NewReader("NAME=Foo\n"))
	if name != "Foo" || version != "" {
		t.Fatalf("fallback to NAME = %q %q", name, version)
	}
}

func TestFactsAreFilled(t *testing.T) {
	f := Real{}.Facts()
	if f.Hostname == "" || f.NCPU < 1 || f.GOARCH == "" {
		t.Fatalf("facts = %+v", f)
	}
}
