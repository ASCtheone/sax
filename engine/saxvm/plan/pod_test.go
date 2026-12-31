package plan

import (
	"testing"

	specs "github.com/opencontainers/runtime-spec/specs-go"

	"github.com/asc/sax/engine/saxvm/proto"
)

func TestRoleOf(t *testing.T) {
	for _, tc := range []struct {
		ann, id string
		role    Role
		sb      string
	}{
		{"", "c1", Alone, ""},
		{"  ", "c1", Alone, ""},
		{"c1", "c1", Sandbox, "c1"},
		{"c1", "c2", Member, "c1"},
	} {
		sp := &specs.Spec{}
		if tc.ann != "" {
			sp.Annotations = map[string]string{SandboxAnnotation: tc.ann}
		}
		role, sb := RoleOf(sp, tc.id)
		if role != tc.role || sb != tc.sb {
			t.Errorf("%q/%s: %v %q", tc.ann, tc.id, role, sb)
		}
	}
}

func TestForMember(t *testing.T) {
	p, err := Build(baseSpec())
	if err != nil {
		t.Fatal(err)
	}
	m := p.ForMember(proto.MemberDir(3))
	if m.Binds[0].Rel != "c/3/m/0" || m.Binds[1].Rel != "c/3/m/1" || m.Binds[0].Source != p.Binds[0].Source {
		t.Fatalf("binds %+v", m.Binds)
	}
	if m.Setup.Mounts[2].Source != "c/3/m/0" || m.Setup.Mounts[3].Source != "c/3/m/1" || m.Setup.Mounts[0].Source != "proc" {
		t.Fatalf("mounts %+v", m.Setup.Mounts)
	}
	if m.Setup.Hostname != "" || !m.Setup.Readonly {
		t.Fatalf("setup %+v", m.Setup)
	}
	// the plan it came from is unchanged
	if p.Binds[0].Rel != "m/0" || p.Setup.Mounts[2].Source != "m/0" || p.Setup.Hostname != "web" {
		t.Fatalf("changed: %+v", p)
	}
	if err := (proto.Member{ID: "x", Dir: proto.MemberDir(3), Setup: m.Setup}).Validate(); err != nil {
		t.Fatal(err)
	}
}
