package agent

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
)

func TestSecuritySpec(t *testing.T) {
	uid, gid, other := int64(1000), int64(2000), int64(3000)
	no := false
	p := &corev1.Pod{Spec: corev1.PodSpec{SecurityContext: &corev1.PodSecurityContext{RunAsUser: &uid, RunAsGroup: &gid,
		Sysctls: []corev1.Sysctl{{Name: "kernel.shm_rmid_forced", Value: "1"}, {Name: "net.ipv4.ip_forward", Value: "1"}}}}}
	c := &corev1.Container{Name: "c", SecurityContext: &corev1.SecurityContext{RunAsUser: &other, AllowPrivilegeEscalation: &no}}
	s, err := containerSpec(context.Background(), &tokenObjects{now: time.Now}, p, c, "sb", "", 0, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.User != "3000:2000" {
		t.Errorf("user %q: the container's user, the pod's group", s.User)
	}
	if len(s.SecurityOpt) != 1 || s.SecurityOpt[0] != "no-new-privileges" {
		t.Errorf("security opts %v", s.SecurityOpt)
	}
	if s.Sysctls["kernel.shm_rmid_forced"] != "1" || s.Sysctls["net.ipv4.ip_forward"] != "1" {
		t.Errorf("sysctls %v", s.Sysctls)
	}
	if sb := sandboxSpec(p, "pause", 0); len(sb.Sysctls) != 2 {
		t.Errorf("sandbox sysctls %v", sb.Sysctls)
	}
	p.Spec.HostNetwork = true
	if got := sysctls(p); len(got) != 1 || got["net.ipv4.ip_forward"] != "" {
		t.Errorf("a host-network pod's net sysctls: %v", got)
	}
	fs := int64(4000)
	p.Spec.SecurityContext.FSGroup, p.Spec.SecurityContext.SupplementalGroups = &fs, []int64{5000}
	if got := groupAdd(p); len(got) != 2 || got[0] != "4000" || got[1] != "5000" {
		t.Errorf("groups %v", got)
	}
	if groupAdd(&corev1.Pod{}) != nil {
		t.Error("groups without a context")
	}
	if sysctls(&corev1.Pod{}) != nil {
		t.Error("sysctls of a pod without any")
	}
	if u, g := runAs(&corev1.Pod{}, &corev1.Container{}); u != nil || g != nil {
		t.Error("runAs without contexts")
	}
	if _, g := runAs(&corev1.Pod{}, &corev1.Container{SecurityContext: &corev1.SecurityContext{RunAsGroup: &gid}}); g == nil || *g != gid {
		t.Error("the container's group")
	}
}
