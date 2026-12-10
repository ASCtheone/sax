//go:build darwin && !arm64

package main

import "github.com/Code-Hex/vz/v4"

// rosettaShare: Rosetta for Linux needs Apple silicon.
func rosettaShare() vz.DirectorySharingDeviceConfiguration { return nil }
