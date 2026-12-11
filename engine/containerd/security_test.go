package containerd

import (
	"context"
	"errors"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"

	"github.com/containerd/containerd/v2/core/containers"
	specs "github.com/opencontainers/runtime-spec/specs-go"

	saxc "github.com/asc/sax/engine/containers"
)

// fakeHost sets what the host's security modules say: AppArmor enabled,
// its profile load failing with loadErr, SELinux, a rootless engine. It
// returns the profiles loaded.
func fakeHost(t *testing.T, aa bool, loadErr error, se, rl bool) *[]string {
	t.Helper()
	var loaded []string
	oldS, oldD, oldL, oldE, oldI, oldR := apparmorSupported, apparmorLoaded, loadAppArmor, selinuxEnabled, initLabels, rootless
	apparmorSupported = func() bool { return aa }
	apparmorLoaded = func(n string) bool { return slices.Contains(loaded, n) }
	loadAppArmor = func(n string) error {
		if loadErr != nil {
			return loadErr
		}
		loaded = append(loaded, n)
		return nil
	}
	selinuxEnabled = func() bool { return se }
	rootless = func() bool { return rl }
	initLabels = func(opts []string) (string, string, error) {
		return "system_u:system_r:container_t:s0:c1,c2", "system_u:object_r:container_file_t:s0:c1,c2", nil
	}
	t.Cleanup(func() {
		apparmorSupported, apparmorLoaded, loadAppArmor, selinuxEnabled, initLabels, rootless = oldS, oldD, oldL, oldE, oldI, oldR
	})
	return &loaded
}

func TestSecurityDefaults(t *testing.T) {
	loaded := fakeHost(t, true, nil, false, false)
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
	fakeHost(t, true, nil, false, false)
	s := applySpec(t, specOpts(saxc.CreateSpec{Path: "/x", Security: saxc.Security{
		Seccomp: "unconfined", AppArmor: "unconfined", NoNewPrivileges: true, UnmaskPaths: true}}))
	if s.Linux.Seccomp != nil || s.Process.ApparmorProfile != "" || !s.Process.NoNewPrivileges {
		t.Fatalf("opt-out: seccomp %v apparmor %q nnp %v", s.Linux.Seccomp != nil, s.Process.ApparmorProfile, s.Process.NoNewPrivileges)
	}

	base := &specs.Spec{Process: &specs.Process{}, Linux: &specs.Linux{MaskedPaths: []string{"/proc/kcore"}, ReadonlyPaths: []string{"/proc/sys"}}}
	if err := withUnmaskedPaths(context.Background(), nil, &containers.Container{}, base); err != nil || base.Linux.MaskedPaths != nil || base.Linux.ReadonlyPaths != nil {
		t.Fatalf("systempaths=unconfined: %v %v", base.Linux, err)
	}

	s = applySpec(t, specOpts(saxc.CreateSpec{Path: "/x", Security: saxc.Security{Seccomp: "unconfined", AppArmor: "my-profile"}}))
	if s.Process.ApparmorProfile != "my-profile" {
		t.Fatalf("named apparmor = %q", s.Process.ApparmorProfile)
	}
}

// Custom profiles read as dockerd reads them: the old "name" field, and
// rules included only with a capability (seccomp needs Linux).
func TestSeccompDockerFormat(t *testing.T) {
	if goruntime.GOOS != "linux" {
		t.Skip("seccomp profiles are read on Linux")
	}
	fakeHost(t, false, nil, false, false)
	profile := `{"defaultAction":"SCMP_ACT_ALLOW","syscalls":[
		{"name":"mkdir","action":"SCMP_ACT_ERRNO"},
		{"names":["mount"],"action":"SCMP_ACT_ERRNO","excludes":{"caps":["CAP_SYS_ADMIN"]}}]}`
	sc := applySpec(t, specOpts(saxc.CreateSpec{Path: "/x", Security: saxc.Security{Seccomp: profile}})).Linux.Seccomp
	if sc == nil || len(sc.Syscalls) != 2 || sc.Syscalls[0].Names[0] != "mkdir" {
		t.Fatalf("profile = %+v", sc)
	}
	sc = applySpec(t, specOpts(saxc.CreateSpec{Path: "/x", CapAdd: []string{"CAP_SYS_ADMIN"}, Security: saxc.Security{Seccomp: profile}})).Linux.Seccomp
	if len(sc.Syscalls) != 1 {
		t.Fatalf("with CAP_SYS_ADMIN the mount rule is excluded: %+v", sc.Syscalls)
	}
}

// A profile that can't be loaded fails the create (it would otherwise run
// unconfined); an unloaded profile is loaded again.
func TestSecurityAppArmorLoad(t *testing.T) {
	fakeHost(t, true, errors.New("apparmor_parser: not found"), false, false)
	if _, err := securityOpts(saxc.CreateSpec{}); err == nil || !strings.Contains(err.Error(), "could not be loaded") {
		t.Fatalf("create with an unloadable profile: %v", err)
	}
	if _, err := securityOpts(saxc.CreateSpec{Privileged: true}); err != nil {
		t.Fatalf("privileged needs no profile: %v", err)
	}

	loaded := fakeHost(t, true, nil, false, false)
	applySpec(t, specOpts(saxc.CreateSpec{Path: "/x"}))
	*loaded = nil // apparmor_parser -R
	s := applySpec(t, specOpts(saxc.CreateSpec{Path: "/x", Security: saxc.Security{AppArmor: "docker-default"}}))
	if len(*loaded) != 1 || s.Process.ApparmorProfile != AppArmorProfile {
		t.Fatalf("docker-default after unload: loaded %q, profile %q", *loaded, s.Process.ApparmorProfile)
	}
}

// Without AppArmor, or on a rootless engine (which can't load profiles),
// containers get none; asking for one by name is an error.
func TestSecurityNoAppArmor(t *testing.T) {
	for _, c := range []struct{ aa, rootless bool }{{false, false}, {true, true}} {
		loaded := fakeHost(t, c.aa, nil, false, c.rootless)
		if s := applySpec(t, specOpts(saxc.CreateSpec{Path: "/x"})); s.Process.ApparmorProfile != "" || len(*loaded) != 0 {
			t.Fatalf("%+v: profile %q, loaded %q", c, s.Process.ApparmorProfile, *loaded)
		}
		if slices.Contains(SecurityOptions(), "name=apparmor") {
			t.Fatalf("%+v: info lists apparmor", c)
		}
		if _, err := securityOpts(saxc.CreateSpec{Security: saxc.Security{AppArmor: "my-profile"}}); err == nil {
			t.Fatalf("%+v: named profile accepted", c)
		}
	}
	fakeHost(t, true, nil, false, true)
	if !slices.Contains(SecurityOptions(), "name=rootless") {
		t.Fatal("rootless engine: info lacks name=rootless")
	}
}

func TestSecuritySELinux(t *testing.T) {
	fakeHost(t, false, nil, false, false)
	s := applySpec(t, specOpts(saxc.CreateSpec{Path: "/x", Security: saxc.Security{Label: []string{"level:s0:c1,c2"}}}))
	if s.Process.SelinuxLabel != "" {
		t.Fatal("label applied with SELinux disabled")
	}
	fakeHost(t, false, nil, true, false)
	s = applySpec(t, specOpts(saxc.CreateSpec{Path: "/x", Security: saxc.Security{Label: []string{"level:s0:c1,c2"}}}))
	if s.Process.SelinuxLabel == "" || s.Linux.MountLabel == "" {
		t.Fatalf("labels: %q %q", s.Process.SelinuxLabel, s.Linux.MountLabel)
	}
	if got := SecurityOptions(); got[len(got)-2] != "name=selinux" {
		t.Fatalf("info = %q", got)
	}
}
