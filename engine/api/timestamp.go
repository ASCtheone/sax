package api

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ParseTimestamp reads a since/until value as dockerd's GetTimestamp
// does: a duration back from now (but "0" is the epoch), an RFC 3339
// time or date (local time when it has no zone), or Unix seconds with an
// optional fraction. Empty is the zero time.
func ParseTimestamp(v string, now time.Time) (time.Time, error) {
	if v == "" {
		return time.Time{}, nil
	}
	if d, err := time.ParseDuration(v); err == nil && v != "0" {
		return now.Add(-d), nil
	}
	local := !strings.ContainsAny(v, "zZ+") && strings.Count(v, "-") != 3
	layout := timeLayout(v, local)
	var t time.Time
	var err error
	if local {
		t, err = time.ParseInLocation(layout, v, time.Local)
	} else {
		t, err = time.Parse(layout, v)
	}
	if err == nil {
		return t, nil
	}
	if !strings.Contains(v, "-") {
		if t, ok := unixTime(v); ok {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid timestamp %q: failed to parse value as time or duration", v)
}

// timeLayout picks the layout dockerd tries for v.
func timeLayout(v string, local bool) string {
	switch {
	case strings.Contains(v, "."):
		if local {
			return "2006-01-02T15:04:05.999999999"
		}
		return time.RFC3339Nano
	case strings.Contains(v, "T"):
		colons := strings.Count(v, ":")
		if !local && !strings.ContainsAny(v, "zZ") && colons > 0 {
			colons-- // the zone offset's colon
		}
		layouts := []string{"2006-01-02T15", "2006-01-02T15:04", "2006-01-02T15:04:05"}
		if !local {
			layouts = []string{"2006-01-02T15Z07:00", "2006-01-02T15:04Z07:00", time.RFC3339}
		}
		return layouts[min(colons, 2)]
	case local:
		return "2006-01-02"
	}
	return "2006-01-02Z07:00"
}

// unixTime reads seconds with an optional fraction of up to 9 digits.
func unixTime(v string) (time.Time, bool) {
	secs, frac, hasFrac := strings.Cut(v, ".")
	s, err := strconv.ParseInt(secs, 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	var ns int64
	if hasFrac {
		if len(frac) == 0 || len(frac) > 9 {
			return time.Time{}, false
		}
		if ns, err = strconv.ParseInt((frac + "000000000")[:9], 10, 64); err != nil {
			return time.Time{}, false
		}
	}
	return time.Unix(s, ns), true
}
