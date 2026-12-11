package containerd

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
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
// dockerd's docker-default: generated and loaded on the first container.
const AppArmorProfile = "sax-default"

// The host's security modules; tests replace them.
var (
	apparmorSupported = apparmor.HostSupports
	loadAppArmor      = loadAppArmorProfile // security_linux.go
	selinuxEnabled    = selinux.GetEnabled
	initLabels        = label.InitLabels
)

var (
	apparmorOnce  sync.Once
	apparmorReady bool
)

// defaultAppArmor loads the engine's profile once and reports whether
// containers get it. A host whose profile can't be loaded (no
// apparmor_parser) runs containers without one, as the log says.
func defaultAppArmor() bool {
	apparmorOnce.Do(func() {
		if !apparmorSupported() {
			return
		}
		if err := loadAppArmor(AppArmorProfile); err != nil {
			log.Printf("AppArmor is enabled but profile %s could not be loaded, containers run without it: %v", AppArmorProfile, err)
			return
		}
		apparmorReady = true
	})
	return apparmorReady
}

// SecurityOptions lists the security features /info reports, as dockerd.
func SecurityOptions() []string {
	opts := []string{"name=seccomp,profile=builtin"}
	if defaultAppArmor() {
		opts = append(opts, "name=apparmor")
	}
	if selinuxEnabled() {
		opts = append(opts, "name=selinux")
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
	switch sec.AppArmor {
	case "":
		if !s.Privileged && defaultAppArmor() {
			opts = append(opts, withAppArmor(AppArmorProfile))
		}
	case "unconfined":
	default:
		if !apparmorSupported() {
			return nil, fmt.Errorf("AppArmor profile %q: AppArmor is not enabled on this host", sec.AppArmor)
		}
		opts = append(opts, withAppArmor(sec.AppArmor))
	}
	if sec.NoNewPrivileges {
		opts = append(opts, oci.WithNoNewPrivileges)
	} else {
		opts = append(opts, oci.WithNewPrivileges) // containerd's default spec sets it; dockerd's not
	}
	if sec.UnmaskPaths {
		opts = append(opts, withUnmaskedPaths)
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

// withSeccompJSON applies a seccomp profile given as JSON. Docker's format
// reads as the OCI one: defaultAction and syscalls (names, action, args,
// errnoRet); its archMap and includes/excludes are not applied.
func withSeccompJSON(profile string) oci.SpecOpts {
	return func(_ context.Context, _ oci.Client, _ *containers.Container, s *specs.Spec) error {
		var sc specs.LinuxSeccomp
		if err := json.Unmarshal([]byte(profile), &sc); err != nil {
			return fmt.Errorf("seccomp profile: %w", err)
		}
		if s.Linux == nil {
			s.Linux = &specs.Linux{}
		}
		s.Linux.Seccomp = &sc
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
