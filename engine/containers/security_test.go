package containers

import (
	"strings"
	"testing"
)

func TestParseSecurityOpt(t *testing.T) {
	profile := `{"defaultAction":"SCMP_ACT_ERRNO","syscalls":[{"names":["read"],"action":"SCMP_ACT_ALLOW"}]}`
	for _, c := range []struct {
		opts []string
		want Security
		err  string
	}{
		{nil, Security{}, ""},
		{[]string{"seccomp=unconfined", "apparmor=unconfined"}, Security{Seccomp: "unconfined", AppArmor: "unconfined"}, ""},
		{[]string{"seccomp:unconfined"}, Security{Seccomp: "unconfined"}, ""}, // the old form
		{[]string{"seccomp=" + profile}, Security{Seccomp: profile}, ""},
		{[]string{"apparmor=my-profile"}, Security{AppArmor: "my-profile"}, ""},
		{[]string{"no-new-privileges"}, Security{NoNewPrivileges: true}, ""},
		{[]string{"no-new-privileges=true"}, Security{NoNewPrivileges: true}, ""},
		{[]string{"no-new-privileges:false"}, Security{}, ""},
		{[]string{"systempaths=unconfined"}, Security{UnmaskPaths: true}, ""},
		{[]string{"label=disable", "label=type:svirt_apache_t"}, Security{Label: []string{"disable", "type:svirt_apache_t"}}, ""},
		{[]string{"no-new-privileges=maybe"}, Security{}, "no-new-privileges"},
		{[]string{"systempaths=on"}, Security{}, "systempaths"},
		{[]string{"seccomp={not json"}, Security{}, "seccomp"},
		{[]string{"frobnicate=1"}, Security{}, "invalid --security-opt"},
		{[]string{"apparmor="}, Security{}, "apparmor"},
	} {
		got, err := ParseSecurityOpt(c.opts)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%q: error %v, want %q", c.opts, err, c.err)
			}
			continue
		}
		if err != nil || got.Seccomp != c.want.Seccomp || got.AppArmor != c.want.AppArmor || got.NoNewPrivileges != c.want.NoNewPrivileges ||
			got.UnmaskPaths != c.want.UnmaskPaths || strings.Join(got.Label, ",") != strings.Join(c.want.Label, ",") {
			t.Errorf("%q = %+v %v, want %+v", c.opts, got, err, c.want)
		}
	}
}
