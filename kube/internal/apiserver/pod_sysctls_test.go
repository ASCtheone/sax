package apiserver

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

func TestValidateSysctls(t *testing.T) {
	sc := &corev1.PodSecurityContext{Sysctls: []corev1.Sysctl{
		{Name: "foo-", Value: "bar"}, {Name: "kernel.shmmax", Value: "1"}, {Name: "safe-and-unsafe", Value: "1"},
		{Name: "bar..", Value: "42"}, {Name: "kernel.shmmax", Value: "2"}, {Name: ""}, {Name: strings.Repeat("a", 254)},
		{Name: "net.ipv4.ip_forward", Value: "1"},
	}}
	got := validateSysctls(sc, true, field.NewPath("spec", "securityContext", "sysctls")).ToAggregate().Error()
	for _, want := range []string{`Invalid value: "foo-"`, `Invalid value: "bar.."`, "Duplicate value", "Required value", "Too long", "hostNetwork"} {
		if !strings.Contains(got, want) {
			t.Errorf("want %q in %s", want, got)
		}
	}
	if strings.Contains(got, "safe-and-unsafe") || strings.Contains(got, "[1].name") {
		t.Errorf("valid names refused: %s", got)
	}
	if errs := validateSysctls(nil, false, field.NewPath("x")); errs != nil {
		t.Errorf("no context: %v", errs)
	}
	if errs := validateSysctls(&corev1.PodSecurityContext{Sysctls: []corev1.Sysctl{{Name: "net.core.somaxconn"}, {Name: "kernel/shm_rmid_forced"}}}, false, field.NewPath("x")); len(errs) != 0 {
		t.Errorf("valid sysctls: %v", errs)
	}
	errs := validatePodSpec(&corev1.PodSpec{SecurityContext: sc}, field.NewPath("spec"))
	if !strings.Contains(errs.ToAggregate().Error(), `"foo-"`) {
		t.Errorf("the pod's spec: %v", errs)
	}
}
