package containerd

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/containerd/containerd/v2/contrib/seccomp"
	"github.com/containerd/containerd/v2/core/containers"
	"github.com/containerd/containerd/v2/pkg/apparmor"
	"github.com/containerd/containerd/v2/pkg/oci"
	specs "github.com/opencontainers/runtime-spec/specs-go"
	"github.com/opencontainers/selinux/go-selinux"
	"github.com/opencontainers/selinux/go-selinux/label"

	saxc "github.com/asc/sax/engine/containers"
)

// AppArmorProfile is the engine's AppArmor profile for containers, as
// dockerd's docker-default (an alias of it here): generated and loaded
// when a container needs it and it is not loaded.
const AppArmorProfile = "sax-default"

// The host's security modules; tests replace them.
var (
	apparmorSupported = apparmor.HostSupports
	apparmorLoaded    = apparmorProfileLoaded // security_linux.go
	loadAppArmor      = loadAppArmorProfile   // security_linux.go
	loadSeccomp       = loadSeccompProfile    // security_linux.go
	selinuxEnabled    = selinux.GetEnabled
	initLabels        = label.InitLabels
	rootless          = func() bool { return os.Getenv("ROOTLESSKIT_STATE_DIR") != "" }
)

var apparmorMu sync.Mutex

// useAppArmor reports whether containers get AppArmor profiles: the host
// has AppArmor and the engine may load profiles (a rootless engine may
// not, so it uses none, as rootless dockerd).
func useAppArmor() bool { return apparmorSupported() && !rootless() }

// ensureAppArmor loads the engine's profile unless it is loaded: on each
// create, so a profile unloaded since (apparmor_parser -R) comes back, and
// a failed load fails the create rather than running it unconfined.
func ensureAppArmor() error {
	apparmorMu.Lock()
	defer apparmorMu.Unlock()
	if apparmorLoaded(AppArmorProfile) {
		return nil
	}
	if err := loadAppArmor(AppArmorProfile); err != nil {
		return fmt.Errorf("AppArmor is enabled but the profile %s could not be loaded (is apparmor_parser installed?): %w", AppArmorProfile, err)
	}
	return nil
}

// SecurityOptions lists the security features /info reports, as dockerd.
func SecurityOptions() []string {
	opts := []string{"name=seccomp,profile=builtin"}
	if useAppArmor() {
		opts = append(opts, "name=apparmor")
	}
	if selinuxEnabled() {
		opts = append(opts, "name=selinux")
	}
	if rootless() {
		opts = append(opts, "name=rootless")
	}
	return append(opts, "name=cgroupns")
}

// securityOpts are the container's seccomp, AppArmor, SELinux and
// no-new-privileges settings. Privileged containers run unconfined unless
// given a profile by name, as with dockerd.
func securityOpts(s saxc.CreateSpec) ([]oci.SpecOpts, error) {
	sec := s.Security
	var opts []oci.SpecOpts
	if !s.Privileged {
		switch sec.Seccomp {
		case "":
			opts = append(opts, seccomp.WithDefaultProfile())
		case "unconfined":
		default:
			opts = append(opts, withSeccompJSON(sec.Seccomp))
		}
	}
	aa, err := appArmorOpt(sec.AppArmor, s.Privileged)
	if err != nil {
		return nil, err
	}
	if aa != nil {
		opts = append(opts, aa)
	}
	if sec.NoNewPrivileges {
		opts = append(opts, oci.WithNoNewPrivileges)
	} else {
		opts = append(opts, oci.WithNewPrivileges) // containerd's default spec sets it; dockerd's not
	}
	if sec.UnmaskPaths {
		opts = append(opts, withUnmaskedPaths)
	}
	if sec.MaskedPaths != nil || sec.ReadonlyPaths != nil {
		opts = append(opts, withPaths(sec.MaskedPaths, sec.ReadonlyPaths))
	}
	if len(sec.Label) > 0 && selinuxEnabled() {
		process, mount, err := initLabels(sec.Label)
		if err != nil {
			return nil, fmt.Errorf("SELinux label %q: %w", strings.Join(sec.Label, ","), err)
		}
		opts = append(opts, oci.WithSelinuxLabel(process), withMountLabel(mount))
	}
	return opts, nil
}

// appArmorOpt is the container's AppArmor profile: the engine's by
// default (none for privileged containers), none when unconfined, or one
// loaded on the host by name; docker-default is the engine's.
func appArmorOpt(profile string, privileged bool) (oci.SpecOpts, error) {
	switch profile {
	case "unconfined":
		return nil, nil
	case "":
		if privileged || !useAppArmor() {
			return nil, nil
		}
		profile = AppArmorProfile
	case "docker-default":
		profile = AppArmorProfile
	}
	if !useAppArmor() {
		return nil, fmt.Errorf("AppArmor profile %q: AppArmor is not available to this engine (not enabled on the host, or a rootless engine)", profile)
	}
	if profile == AppArmorProfile {
		if err := ensureAppArmor(); err != nil {
			return nil, err
		}
	}
	return withAppArmor(profile), nil
}

// withSeccompJSON applies a seccomp profile in Docker's format, read as
// dockerd reads it (architectures, includes and excludes by capability
// and kernel, the old "name" field).
func withSeccompJSON(profile string) oci.SpecOpts {
	return func(_ context.Context, _ oci.Client, _ *containers.Container, s *specs.Spec) error {
		sc, err := loadSeccomp(profile, s)
		if err != nil {
			return fmt.Errorf("seccomp profile: %w", err)
		}
		if s.Linux == nil {
			s.Linux = &specs.Linux{}
		}
		s.Linux.Seccomp = sc
		return nil
	}
}

func withUnmaskedPaths(_ context.Context, _ oci.Client, _ *containers.Container, s *specs.Spec) error {
	if s.Linux != nil {
		s.Linux.MaskedPaths, s.Linux.ReadonlyPaths = nil, nil
	}
	return nil
}

func withMountLabel(l string) oci.SpecOpts {
	return func(_ context.Context, _ oci.Client, _ *containers.Container, s *specs.Spec) error {
		if s.Linux == nil {
			s.Linux = &specs.Linux{}
		}
		s.Linux.MountLabel = l
		return nil
	}
}

// withAppArmor names the container's AppArmor profile (only Linux applies
// it; containerd's own option refuses to build a spec elsewhere).
func withAppArmor(profile string) oci.SpecOpts {
	return func(_ context.Context, _ oci.Client, _ *containers.Container, s *specs.Spec) error {
		if s.Process == nil {
			s.Process = &specs.Process{}
		}
		s.Process.ApparmorProfile = profile
		return nil
	}
}

// withPaths sets the masked and read-only paths an API client gave.
func withPaths(masked, readonly *[]string) oci.SpecOpts {
	return func(_ context.Context, _ oci.Client, _ *containers.Container, s *specs.Spec) error {
		if s.Linux == nil {
			s.Linux = &specs.Linux{}
		}
		if masked != nil {
			s.Linux.MaskedPaths = *masked
		}
		if readonly != nil {
			s.Linux.ReadonlyPaths = *readonly
		}
		return nil
	}
}
