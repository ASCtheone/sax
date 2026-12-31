//go:build linux

package hostnet

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"github.com/asc/sax/kube/internal/agent"
	"github.com/asc/sax/kube/internal/proxy"
)

var _ agent.PolicyNetwork = (*hostNet)(nil)

// Policies implements agent.PolicyNetwork: the node's NetworkPolicy
// chains in one iptables-restore (so one transaction), stale ones
// removed in it, then the jumps to them first in FORWARD and INPUT.
func (h *hostNet) Policies(ctx context.Context, t proxy.PolicyTables) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	out, err := exec.CommandContext(ctx, "iptables-save", "-t", "filter").Output()
	if err != nil {
		return fmt.Errorf("iptables-save: %w", err)
	}
	if err := restore(ctx, t.WithStale(chains(string(out))).Filter); err != nil {
		return err
	}
	for _, j := range proxy.PolicyJumps() {
		if err := ensureFirst(ctx, j.Table, j.Chain, j.Args); err != nil {
			return err
		}
	}
	return nil
}

// ensureFirst makes a rule the first of a built-in chain: inserted
// before it is deleted further down, so the chain is never without it.
func ensureFirst(ctx context.Context, table, chain string, args []string) error {
	out, err := exec.CommandContext(ctx, "iptables", "-w", "-t", table, "-S", chain).Output()
	if err != nil {
		return fmt.Errorf("iptables -S %s: %w", chain, err)
	}
	insert, deletes := firstJump(string(out), chain, args)
	if insert {
		if err := iptables(ctx, append([]string{"-w", "-t", table, "-I", chain, "1"}, args...)); err != nil {
			return err
		}
	}
	for _, n := range deletes {
		if err := iptables(ctx, []string{"-w", "-t", table, "-D", chain, strconv.Itoa(n)}); err != nil {
			return err
		}
	}
	return nil
}

func iptables(ctx context.Context, args []string) error {
	if out, err := exec.CommandContext(ctx, "iptables", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("iptables %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return nil
}
