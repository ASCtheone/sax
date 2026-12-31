package hostnet

import (
	"slices"
	"strings"
)

// firstJump says how to make the rule args the first of chain, and
// there once, given the chain's rules (iptables -S): whether to insert
// it at the top, and which rules to delete then, last first. The policy
// jump must come before the node's own chains that accept pods' traffic.
func firstJump(listing, chain string, args []string) (insert bool, deletes []int) {
	want := "-A " + chain + " " + strings.Join(args, " ")
	var at []int
	n := 0
	for _, line := range strings.Split(listing, "\n") {
		if !strings.HasPrefix(line, "-A "+chain+" ") {
			continue
		}
		n++
		if line == want {
			at = append(at, n)
		}
	}
	insert = len(at) == 0 || at[0] != 1
	for _, pos := range at {
		switch {
		case insert:
			deletes = append(deletes, pos+1)
		case pos != 1:
			deletes = append(deletes, pos)
		}
	}
	slices.Reverse(deletes)
	return insert, deletes
}
