//go:build linux

package agent

import "testing"

func TestUnescapeMount(t *testing.T) {
	if got := unescapeMount(`/a\040b\134c`); got != `/a b\c` || unescapeMount("/plain") != "/plain" {
		t.Errorf("unescape %q", got)
	}
	if mounted("/no/such/dir") {
		t.Error("a missing dir is mounted")
	}
}
