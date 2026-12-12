package build

import "strings"

// pipePath is the Windows path of an npipe:// address (npipe:////./pipe/x
// is \\.\pipe\x), or "" for other addresses.
func pipePath(addr string) string {
	rest, ok := strings.CutPrefix(addr, "npipe://")
	if !ok {
		return ""
	}
	return strings.ReplaceAll(rest, "/", `\`)
}
