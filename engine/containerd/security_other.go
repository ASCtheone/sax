//go:build !linux

package containerd

import "errors"

func loadAppArmorProfile(string) error { return errors.New("AppArmor needs Linux") }
