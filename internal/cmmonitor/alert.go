// Package cmmonitor watches a sax engine (Docker API) and sends alerts to
// webhooks: containers that die with an error, run out of memory, turn
// unhealthy or restart in a loop, an engine that stops answering, and a
// disk running full. It also serves /health and /metrics for an uptime
// checker.
package cmmonitor

import (
	"fmt"
	"time"
)

// Kind is what an alert is about.
type Kind string

// The alert kinds.
const (
	KindDie         Kind = "die"          // a container exited non-zero (not a user stop)
	KindOOM         Kind = "oom"          // a container ran out of memory
	KindUnhealthy   Kind = "unhealthy"    // a health check failed
	KindHealthy     Kind = "healthy"      // an unhealthy container recovered
	KindRestartLoop Kind = "restart_loop" // a container died again and again
	KindEngineDown  Kind = "engine_down"  // the engine did not answer /_ping
	KindEngineUp    Kind = "engine_up"    // the engine answers again
	KindDiskLow     Kind = "disk_low"     // little free space under the engine root
	KindDiskOK      Kind = "disk_ok"      // free space is back
	KindUnitFailed  Kind = "unit_failed"  // a systemd unit failed (sax-alert@)
	KindTest        Kind = "test"         // sax cm monitor test
)

// Severity orders alerts for the receivers that have priorities.
type Severity string

// The severities.
const (
	SevCritical Severity = "critical"
	SevWarning  Severity = "warning"
	SevResolved Severity = "resolved"
	SevInfo     Severity = "info"
)

// Alert is one notification.
type Alert struct {
	Kind      Kind      `json:"kind"`
	Severity  Severity  `json:"severity"`
	Title     string    `json:"title"`
	Text      string    `json:"text"`
	Container string    `json:"container,omitempty"` // name
	Project   string    `json:"project,omitempty"`   // compose project
	Host      string    `json:"host,omitempty"`
	Time      time.Time `json:"time"`
	// Suppressed counts the alerts of the same kind and container the
	// rate limit held back since the last one sent.
	Suppressed int `json:"suppressed,omitempty"`
}

// severityOf is kind's severity.
func severityOf(k Kind) Severity {
	switch k {
	case KindDie, KindOOM, KindRestartLoop, KindEngineDown, KindUnitFailed:
		return SevCritical
	case KindUnhealthy, KindDiskLow:
		return SevWarning
	case KindHealthy, KindEngineUp, KindDiskOK:
		return SevResolved
	}
	return SevInfo
}

// newAlert is an alert of kind with its severity.
func newAlert(k Kind, at time.Time, title, text string) Alert {
	return Alert{Kind: k, Severity: severityOf(k), Title: title, Text: text, Time: at}
}

// key identifies what the rate limit counts together.
func (a Alert) key() string { return string(a.Kind) + "/" + a.Container }

// withSuppressed is a copy of a carrying a count of held-back alerts.
func (a Alert) withSuppressed(n int) Alert {
	a.Suppressed = n
	return a
}

// withHost is a copy of a naming the host.
func (a Alert) withHost(h string) Alert {
	a.Host = h
	return a
}

// body is the alert's text with the host and the suppressed count.
func (a Alert) body() string {
	s := a.Text
	if a.Suppressed > 0 {
		s += fmt.Sprintf(" (%d more like this were held back)", a.Suppressed)
	}
	if a.Host != "" {
		s += " [host " + a.Host + "]"
	}
	return s
}
