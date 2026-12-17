package plan

import (
	"strings"
	"testing"

	"github.com/asc/sax/engine/saxvm/proto"
)

func TestInitModeFromTheCommand(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"/sbin/init"}, proto.InitSystemd},
		{[]string{"/usr/sbin/init"}, proto.InitSystemd},
		{[]string{"/lib/systemd/systemd", "--log-level=info"}, proto.InitSystemd},
		{[]string{"/usr/lib/systemd/systemd"}, proto.InitSystemd},
		{[]string{"/bin/sh", "-c", "/sbin/init"}, ""},
		{[]string{"init"}, ""}, // a PATH lookup: not what a systemd image names
		{[]string{"/usr/local/bin/systemd-like"}, ""},
	} {
		sp := baseSpec()
		sp.Process.Args = tc.args
		p, err := Build(sp)
		if err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		if p.Setup.Init != tc.want {
			t.Errorf("%v: init %q, want %q", tc.args, p.Setup.Init, tc.want)
		}
	}
}

func TestInitModeFromTheAnnotation(t *testing.T) {
	for _, tc := range []struct {
		value, cmd, want string
	}{
		{"systemd", "/bin/my-entrypoint", proto.InitSystemd},
		{"none", "/sbin/init", ""},
	} {
		sp := baseSpec()
		sp.Process.Args = []string{tc.cmd}
		sp.Annotations = map[string]string{InitAnnotation: tc.value}
		p, err := Build(sp)
		if err != nil {
			t.Fatalf("%s: %v", tc.value, err)
		}
		if p.Setup.Init != tc.want {
			t.Errorf("%s with %s: init %q, want %q", tc.value, tc.cmd, p.Setup.Init, tc.want)
		}
	}
}

func TestInitModeRefusesAnUnknownAnnotation(t *testing.T) {
	sp := baseSpec()
	sp.Annotations = map[string]string{InitAnnotation: "openrc"}
	if _, err := Build(sp); err == nil || !strings.Contains(err.Error(), "openrc") {
		t.Fatalf("want a refusal naming openrc, got %v", err)
	}
}
