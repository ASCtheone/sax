package containerd

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/containerd/containerd/v2/core/containers"
	specs "github.com/opencontainers/runtime-spec/specs-go"

	saxc "github.com/asc/sax/engine/containers"
)

// fakeHost sets what the host's security modules say, and resets the
// once-loaded AppArmor state.
func fakeHost(t *testing.T, aa bool, loadErr error, se bool) *[]string {
	t.Helper()
	var loaded []string
	oldS, oldL, oldE, oldI := apparmorSupported, loadAppArmor, selinuxEnabled, initLabels
	apparmorSupported = func() bool { return aa }
	loadAppArmor = func(n string) error { loaded = append(loaded, n); return loadErr }
	selinuxEnabled = func() bool { return se }
	initLabels = func(opts []string) (string, string, error) {
		return "system_u:system_r:container_t:s0:c1,c2", "system_u:object_r:container_file_t:s0:c1,c2", nil
	}
	apparmorOnce, apparmorReady = sync.Once{}, false
	t.Cleanup(func() {
		apparmorSupported, loadAppArmor, selinuxEnabled, initLabels = oldS, oldL, oldE, oldI
		apparmorOnce, apparmorReady = sync.Once{}, false
	})
	return &loaded
}

func TestSecurityDefaults(t *testing.T) {
	loaded := fakeHost(t, true, nil, false)
	// containerd's default spec sets no_new_privs; dockerd's does not
	s := &specs.Spec{Process: &specs.Process{NoNewPrivileges: true, Capabilities: &specs.LinuxCapabilities{Bounding: []string{"CAP_CHOWN"}}},
		Linux: &specs.Linux{}}
	for _, o := range specOpts(saxc.CreateSpec{Path: "/x"}) {
		if err := o(context.Background(), nil, &containers.Container{}, s); err != nil {
			t.Fatal(err)
		}
	}
	if s.Linux.Seccomp == nil || s.Process.ApparmorProfile != AppArmorProfile || s.Process.NoNewPrivileges {
		t.Fatalf("defaults: seccomp %v apparmor %q nnp %v", s.Linux.Seccomp != nil, s.Process.ApparmorProfile, s.Process.NoNewPrivileges)
	}
	applySpec(t, specOpts(saxc.CreateSpec{Path: "/x"}))
	if len(*loaded) != 1 {
		t.Fatalf("profile loaded %d times", len(*loaded))
	}
	if got := SecurityOptions(); len(got) != 3 || got[0] != "name=seccomp,profile=builtin" || got[1] != "name=apparmor" {
		t.Fatalf("info = %q", got)
	}

	p := applySpec(t, specOpts(saxc.CreateSpec{Path: "/x", Privileged: true}))
	if p.Linux.Seccomp != nil || p.Process.ApparmorProfile != "" {
		t.Fatalf("privileged: seccomp %v apparmor %q", p.Linux.Seccomp != nil, p.Process.ApparmorProfile)
	}
}

func TestSecurityOptOut(t *testing.T) {
	fakeHost(t, true, nil, false)
	s := applySpec(t, specOpts(saxc.CreateSpec{Path: "/x", Security: saxc.Security{
		Seccomp: "unconfined", AppArmor: "unconfined", NoNewPrivileges: true, UnmaskPaths: true}}))
	if s.Linux.Seccomp != nil || s.Process.ApparmorProfile != "" || !s.Process.NoNewPrivileges {
		t.Fatalf("opt-out: seccomp %v apparmor %q nnp %v", s.Linux.Seccomp != nil, s.Process.ApparmorProfile, s.Process.NoNewPrivileges)
	}

	base := &specs.Spec{Process: &specs.Process{}, Linux: &specs.Linux{MaskedPaths: []string{"/proc/kcore"}, ReadonlyPaths: []string{"/proc/sys"}}}
	if err := withUnmaskedPaths(context.Background(), nil, &containers.Container{}, base); err != nil || base.Linux.MaskedPaths != nil || base.Linux.ReadonlyPaths != nil {
		t.Fatalf("systempaths=unconfined: %v %v", base.Linux, err)
	}

	s = applySpec(t, specOpts(saxc.CreateSpec{Path: "/x", Security: saxc.Security{
		Seccomp:  `{"defaultAction":"SCMP_ACT_ERRNO","syscalls":[{"names":["read","write"],"action":"SCMP_ACT_ALLOW"}]}`,
		AppArmor: "my-profile"}}))
	if sc := s.Linux.Seccomp; sc == nil || sc.DefaultAction != specs.ActErrno || len(sc.Syscalls) != 1 || sc.Syscalls[0].Names[1] != "write" {
		t.Fatalf("custom seccomp = %+v", s.Linux.Seccomp)
	}
	if s.Process.ApparmorProfile != "my-profile" {
		t.Fatalf("named apparmor = %q", s.Process.ApparmorProfile)
	}
}

// Without AppArmor (or with a profile that can't load), containers run
// without one; asking for a profile by name is an error.
func TestSecurityNoAppArmor(t *testing.T) {
	fakeHost(t, true, errors.New("apparmor_parser: not found"), false)
	if s := applySpec(t, specOpts(saxc.CreateSpec{Path: "/x"})); s.Process.ApparmorProfile != "" {
		t.Fatalf("profile set although it did not load: %q", s.Process.ApparmorProfile)
	}
	if got := SecurityOptions(); len(got) != 2 {
		t.Fatalf("info = %q", got)
	}

	fakeHost(t, false, nil, false)
	if _, err := securityOpts(saxc.CreateSpec{Security: saxc.Security{AppArmor: "my-profile"}}); err == nil {
		t.Fatal("named profile on a host without AppArmor")
	}
}

func TestSecuritySELinux(t *testing.T) {
	fakeHost(t, false, nil, false)
	s := applySpec(t, specOpts(saxc.CreateSpec{Path: "/x", Security: saxc.Security{Label: []string{"level:s0:c1,c2"}}}))
	if s.Process.SelinuxLabel != "" {
		t.Fatal("label applied with SELinux disabled")
	}
	fakeHost(t, false, nil, true)
	s = applySpec(t, specOpts(saxc.CreateSpec{Path: "/x", Security: saxc.Security{Label: []string{"level:s0:c1,c2"}}}))
	if s.Process.SelinuxLabel == "" || s.Linux.MountLabel == "" {
		t.Fatalf("labels: %q %q", s.Process.SelinuxLabel, s.Linux.MountLabel)
	}
	if got := SecurityOptions(); got[len(got)-2] != "name=selinux" {
		t.Fatalf("info = %q", got)
	}
}
