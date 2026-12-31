package hostnet

import (
	"reflect"
	"testing"
)

func TestFirstJump(t *testing.T) {
	args := []string{"-j", "SAXK-NETPOL"}
	cases := map[string]struct {
		listing string
		insert  bool
		deletes []int
	}{
		"missing": {"-P FORWARD DROP\n-A FORWARD -j SAXK-FORWARD\n", true, nil},
		"first":   {"-P FORWARD DROP\n-A FORWARD -j SAXK-NETPOL\n-A FORWARD -j SAXK-FORWARD\n", false, nil},
		// another jump was put in front of it: in again first, then the
		// old one out (after the insert, it is a rule further down)
		"behind": {"-P FORWARD ACCEPT\n-A FORWARD -j SAXK-FORWARD\n-A FORWARD -j SAXK-NETPOL\n", true, []int{3}},
		"twice":  {"-A FORWARD -j SAXK-NETPOL\n-A FORWARD -j SAXK-SERVICES\n-A FORWARD -j SAXK-NETPOL\n", false, []int{3}},
		"twice, behind": {"-A FORWARD -j X\n-A FORWARD -j SAXK-NETPOL\n-A FORWARD -j SAXK-NETPOL\n",
			true, []int{4, 3}},
		"other chains": {"-A INPUT -j SAXK-NETPOL\n-A FORWARD -j X\n", true, nil},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			insert, deletes := firstJump(c.listing, "FORWARD", args)
			if insert != c.insert || !reflect.DeepEqual(deletes, c.deletes) {
				t.Errorf("insert %v deletes %v, want %v %v", insert, deletes, c.insert, c.deletes)
			}
		})
	}
}
