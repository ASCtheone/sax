package api

import (
	"strconv"
	"strings"
)

const (
	// MaxAPIVersion is the newest Docker Engine API version served (the
	// github.com/moby/moby/api module these types come from).
	MaxAPIVersion = "1.57"
	// MinAPIVersion matches Docker Engine 29's minimum.
	MinAPIVersion = "1.44"
)

// splitVersion takes an optional "/v<major>.<minor>" prefix off path.
func splitVersion(path string) (version, rest string) {
	if !strings.HasPrefix(path, "/v") {
		return "", path
	}
	seg, after, _ := strings.Cut(path[2:], "/")
	major, minor, ok := strings.Cut(seg, ".")
	if !ok || !isDigits(major) || !isDigits(minor) {
		return "", path
	}
	return seg, "/" + after
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// compareVersions compares dotted numeric versions: -1, 0 or 1.
func compareVersions(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < max(len(as), len(bs)); i++ {
		x, y := part(as, i), part(bs, i)
		switch {
		case x < y:
			return -1
		case x > y:
			return 1
		}
	}
	return 0
}

func part(p []string, i int) int {
	if i >= len(p) {
		return -1
	}
	n, _ := strconv.Atoi(p[i])
	return n
}
