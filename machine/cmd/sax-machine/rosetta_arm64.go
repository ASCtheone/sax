//go:build darwin && arm64

package main

import (
	"fmt"
	"os"

	"github.com/Code-Hex/vz/v4"
)

// rosettaShare is the virtio-fs device (tag "rosetta") that gives the guest
// Apple's Rosetta for x86-64 Linux binaries, or nil, with the reason on
// stderr, when this Mac cannot share it.
func rosettaShare() vz.DirectorySharingDeviceConfiguration {
	switch vz.LinuxRosettaDirectoryShareAvailability() {
	case vz.LinuxRosettaAvailabilityInstalled:
	case vz.LinuxRosettaAvailabilityNotInstalled:
		fmt.Fprintln(os.Stderr, logPrefix, "Rosetta is not installed: x86-64 containers run under QEMU (slower). "+
			"Install it with: softwareupdate --install-rosetta --agree-to-license")
		return nil
	default:
		fmt.Fprintln(os.Stderr, logPrefix, "this macOS cannot share Rosetta with Linux VMs: x86-64 containers run under QEMU (slower)")
		return nil
	}
	share, err := vz.NewLinuxRosettaDirectoryShare()
	if err != nil {
		fmt.Fprintln(os.Stderr, logPrefix, "rosetta share:", err)
		return nil
	}
	dev, err := vz.NewVirtioFileSystemDeviceConfiguration("rosetta")
	if err != nil {
		fmt.Fprintln(os.Stderr, logPrefix, "rosetta device:", err)
		return nil
	}
	dev.SetDirectoryShare(share)
	return dev
}
