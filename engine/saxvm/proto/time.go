package proto

import (
	"encoding/binary"
	"fmt"
	"time"
)

// minTime is the earliest wall clock a TypeSetTime frame may set: a host
// clock before it is wrong, and setting it would break TLS in the guest.
var minTime = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

// TimeBytes is a TypeSetTime payload: t in Unix nanoseconds.
func TimeBytes(t time.Time) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, uint64(t.UnixNano()))
	return b
}

// Time reads a TypeSetTime payload, refusing a clock before 2020.
func Time(p []byte) (time.Time, error) {
	if len(p) != 8 {
		return time.Time{}, fmt.Errorf("time frame of %d bytes", len(p))
	}
	t := time.Unix(0, int64(binary.BigEndian.Uint64(p)))
	if t.Before(minTime) {
		return time.Time{}, fmt.Errorf("time %v is before %v", t.UTC(), minTime)
	}
	return t, nil
}
