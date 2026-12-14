//go:build darwin

package main

import (
	"fmt"

	"github.com/Code-Hex/vz/v4"
)

// wantNested says whether the VM gets nested virtualization: KVM inside
// the machine, so saxvm (docker run --isolation vm) can run containers in
// VMs of their own. Only for the container machine (-cm, -docker), and
// only where the Mac has it (M3 or later, macOS 15 or later).
func wantNested(o options, supported bool) bool {
	return o.nested && (o.cm || o.docker) && supported
}

// addPlatform gives the VM a generic platform with nested virtualization
// when wantNested; it returns whether it did.
func addPlatform(cfg *vz.VirtualMachineConfiguration, o options) (bool, error) {
	if !wantNested(o, vz.IsNestedVirtualizationSupported()) {
		return false, nil
	}
	p, err := vz.NewGenericPlatformConfiguration()
	if err != nil {
		return false, fmt.Errorf("platform: %w", err)
	}
	if err := p.SetNestedVirtualizationEnabled(true); err != nil {
		return false, fmt.Errorf("nested virtualization: %w", err)
	}
	cfg.SetPlatformVirtualMachineConfiguration(p)
	return true, nil
}
