package proto

import (
	"strings"
	"testing"
)

func TestMemberValidate(t *testing.T) {
	ok := Member{ID: "abc123", Dir: MemberDir(2), Setup: Setup{Mounts: []Mount{
		{Dest: "/data", Source: "c/2/m/0", Bind: true},
		{Dest: "/proc", Type: "proc", Source: "proc"},
	}}}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	if MemberDir(2) != "c/2" {
		t.Fatalf("dir %s", MemberDir(2))
	}
	for name, tc := range map[string]struct {
		m    Member
		want string
	}{
		"bad id":           {Member{ID: "../x", Dir: "c/1"}, "member id"},
		"empty id":         {Member{Dir: "c/1"}, "member id"},
		"dir outside":      {Member{ID: "a", Dir: "rootfs"}, "directory"},
		"dir traversal":    {Member{ID: "a", Dir: "c/../m"}, "directory"},
		"network":          {Member{ID: "a", Dir: "c/1", Setup: Setup{Net: []Link{{Name: "eth0", MAC: "x"}}}}, "network"},
		"pod":              {Member{ID: "a", Dir: "c/1", Setup: Setup{Pod: true}}, "pod"},
		"other's bind":     {Member{ID: "a", Dir: "c/1", Setup: Setup{Mounts: []Mount{{Dest: "/d", Source: "c/2/m/0", Bind: true}}}}, "member's directory"},
		"sandbox's bind":   {Member{ID: "a", Dir: "c/1", Setup: Setup{Mounts: []Mount{{Dest: "/d", Source: "m/0", Bind: true}}}}, "member's directory"},
		"escaping bind":    {Member{ID: "a", Dir: "c/1", Setup: Setup{Mounts: []Mount{{Dest: "/d", Source: "c/1/../../m", Bind: true}}}}, "outside"},
		"absolute bind":    {Member{ID: "a", Dir: "c/1", Setup: Setup{Mounts: []Mount{{Dest: "/d", Source: "/etc", Bind: true}}}}, "outside"},
		"relative dest":    {Member{ID: "a", Dir: "c/1", Setup: Setup{Mounts: []Mount{{Dest: "d", Source: "c/1/m/0", Bind: true}}}}, "not absolute"},
		"lookalike prefix": {Member{ID: "a", Dir: "c/1", Setup: Setup{Mounts: []Mount{{Dest: "/d", Source: "c/10/m/0", Bind: true}}}}, "member's directory"},
	} {
		err := tc.m.Validate()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", name, err, tc.want)
		}
	}
	if err := (Member{ID: "abc"}).ValidateRemove(); err != nil {
		t.Fatal(err)
	}
	if err := (Member{ID: "a/b"}).ValidateRemove(); err == nil {
		t.Fatal("a path as an id")
	}
}
