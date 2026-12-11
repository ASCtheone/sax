package containerd

import capparmor "github.com/containerd/containerd/v2/contrib/apparmor"

// loadAppArmorProfile generates and loads the named default profile with
// apparmor_parser, unless it is loaded.
func loadAppArmorProfile(name string) error { return capparmor.LoadDefaultProfile(name) }
