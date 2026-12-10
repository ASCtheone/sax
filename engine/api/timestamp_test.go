package api

import (
	"testing"
	"time"
)

func TestParseTimestamp(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	local := func(y int, mo time.Month, d, h, mi, s, ns int) time.Time {
		return time.Date(y, mo, d, h, mi, s, ns, time.Local)
	}
	for in, want := range map[string]time.Time{
		"":                               {},
		"10m":                            now.Add(-10 * time.Minute),
		"0":                              time.Unix(0, 0), // the epoch, not now
		"1700000000":                     time.Unix(1700000000, 0),
		"1700000000.25":                  time.Unix(1700000000, 250000000),
		"2017-01-04":                     local(2017, 1, 4, 0, 0, 0, 0),
		"2017-01-04T13":                  local(2017, 1, 4, 13, 0, 0, 0),
		"2017-01-04T13:10":               local(2017, 1, 4, 13, 10, 0, 0),
		"2017-01-04T13:10:00":            local(2017, 1, 4, 13, 10, 0, 0),
		"2017-01-04T13:10:00.5":          local(2017, 1, 4, 13, 10, 0, 500000000),
		"2017-01-04T13:10:00Z":           time.Date(2017, 1, 4, 13, 10, 0, 0, time.UTC),
		"2017-01-04T13:10:00+02:00":      time.Date(2017, 1, 4, 11, 10, 0, 0, time.UTC),
		"2017-01-04T13:10+02:00":         time.Date(2017, 1, 4, 11, 10, 0, 0, time.UTC),
		"2017-01-04T13:10:00.123456789Z": time.Date(2017, 1, 4, 13, 10, 0, 123456789, time.UTC),
		"2017-01-04Z":                    time.Date(2017, 1, 4, 0, 0, 0, 0, time.UTC),
	} {
		got, err := ParseTimestamp(in, now)
		if err != nil || !got.Equal(want) {
			t.Errorf("%q = %v %v, want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"soon", "2017-13-45", "17000.", "1.1234567890", "x.5"} {
		if _, err := ParseTimestamp(bad, now); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
