package cmmonitor

import "fmt"

// DiskUsage is a filesystem's size and the space left to unprivileged
// users.
type DiskUsage struct {
	Path  string `json:"path"`
	Total uint64 `json:"total_bytes"`
	Free  uint64 `json:"free_bytes"`
}

// FreePercent is the free share of the filesystem, 0–100.
func (d DiskUsage) FreePercent() float64 {
	if d.Total == 0 {
		return 0
	}
	return float64(d.Free) * 100 / float64(d.Total)
}

// DiskLimits says when free space is low: under MinPercent of the total
// or under MinFree bytes. Zero disables a limit.
type DiskLimits struct {
	MinPercent float64
	MinFree    uint64
}

// low reports whether d is under a limit, and which.
func (l DiskLimits) low(d DiskUsage) (bool, string) {
	if l.MinPercent > 0 && d.FreePercent() < l.MinPercent {
		return true, fmt.Sprintf("under %g%%", l.MinPercent)
	}
	if l.MinFree > 0 && d.Free < l.MinFree {
		return true, "under " + humanBytes(l.MinFree)
	}
	return false, ""
}

// humanBytes is n in binary units.
func humanBytes(n uint64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := uint64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
