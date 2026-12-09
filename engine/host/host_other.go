//go:build !linux

package host

import "github.com/asc/sax/engine/api"

// platformFacts: the engine only runs on Linux; other platforms (dev
// builds, tests) report what runtime knows.
func platformFacts(f api.HostFacts) api.HostFacts { return f }
