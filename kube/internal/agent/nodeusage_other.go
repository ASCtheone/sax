//go:build !linux

package agent

import "time"

// readNodeUsage has no figures off Linux (nodes run Linux; a Mac's agent
// runs in its sax machine).
func readNodeUsage(time.Time) (NodeUsage, error) { return NodeUsage{}, errNoNodeUsage }
