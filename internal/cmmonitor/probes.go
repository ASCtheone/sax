package cmmonitor

import (
	"fmt"
	"time"
)

// pingState follows the engine's /_ping answers.
type pingState struct {
	downSince time.Time // first failure of the current outage; zero while up
	alerted   bool      // engine_down went out for this outage
}

// observe returns the state after a ping that failed with err (nil: it
// answered) at now, and the alert that raises, if any.
func (p pingState) observe(err error, now time.Time, downAfter time.Duration) (pingState, *Alert) {
	if err == nil {
		if !p.alerted {
			return pingState{}, nil
		}
		a := newAlert(KindEngineUp, now, "engine_up: sax engine is back",
			fmt.Sprintf("The sax engine answers again after %s down.", now.Sub(p.downSince).Round(time.Second)))
		return pingState{}, &a
	}
	next := p
	if next.downSince.IsZero() {
		next.downSince = now
	}
	if next.alerted || now.Sub(next.downSince) < downAfter {
		return next, nil
	}
	next.alerted = true
	a := newAlert(KindEngineDown, now, "engine_down: sax engine is not answering",
		fmt.Sprintf("The sax engine has not answered for %s: %v", now.Sub(next.downSince).Round(time.Second), err))
	return next, &a
}

// diskState follows the free space under the engine root.
type diskState struct{ low bool }

// observe returns the state after reading d, and the alert a change of
// state raises.
func (s diskState) observe(d DiskUsage, limits DiskLimits, now time.Time) (diskState, *Alert) {
	low, why := limits.low(d)
	switch {
	case low && !s.low:
		a := newAlert(KindDiskLow, now, "disk_low: "+d.Path,
			fmt.Sprintf("Free space under %s is %s (%.1f%% of %s), %s.", d.Path, humanBytes(d.Free), d.FreePercent(), humanBytes(d.Total), why))
		return diskState{low: true}, &a
	case !low && s.low:
		a := newAlert(KindDiskOK, now, "disk_ok: "+d.Path,
			fmt.Sprintf("Free space under %s is back to %s (%.1f%%).", d.Path, humanBytes(d.Free), d.FreePercent()))
		return diskState{}, &a
	}
	return s, nil
}
