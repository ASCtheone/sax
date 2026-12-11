//go:build !linux

package containerd

import (
	"errors"

	specs "github.com/opencontainers/runtime-spec/specs-go"
)

func loadAppArmorProfile(string) error { return errors.New("AppArmor needs Linux") }

func apparmorProfileLoaded(string) bool { return false }

func loadSeccompProfile(string, *specs.Spec) (*specs.LinuxSeccomp, error) {
	return nil, errors.New("seccomp profiles need Linux")
}
