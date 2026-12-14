package mcp

import (
	"context"
	"errors"

	"github.com/asc/sax/internal/sandbox"
)

// maxSandboxDecisions caps sax_cm_sandbox_logs (the engine keeps 1000).
const maxSandboxDecisions = 1000

type sandboxLogsResult struct {
	Name      string             `json:"name"`
	Decisions []sandbox.Decision `json:"decisions"`
}

type sandboxPolicyResult struct {
	Name  string   `json:"name"`
	Allow []string `json:"allow"`
	// Kept: removed rules that stay because they have a credential
	Kept []string `json:"kept,omitempty"`
}

func cmSandboxLogs(ctx context.Context, a toolArgs) (any, error) {
	name := a.str("name")
	tail := min(a.integer("tail", 100), maxSandboxDecisions)
	return withEngine(a, func(e cmEngine) (any, error) {
		out := sandboxLogsResult{Name: name, Decisions: []sandbox.Decision{}}
		err := sandbox.Decisions(ctx, e, name, tail, func(d sandbox.Decision) error {
			out.Decisions = append(out.Decisions, d)
			return nil
		})
		return out, err
	})
}

func cmSandboxPolicy(ctx context.Context, a toolArgs) (any, error) {
	name := a.str("name")
	c := sandbox.PolicyChange{Add: a.strs("add"), Remove: a.strs("remove")}
	if a["set"] != nil { // present, even empty: replace (null: absent)
		if len(c.Add) > 0 || len(c.Remove) > 0 {
			return nil, errors.New("set replaces the list: don't combine it with add or remove")
		}
		c.Replace, c.Set = true, a.strs("set")
	}
	show := !c.Replace && len(c.Add) == 0 && len(c.Remove) == 0
	return withEngine(a, func(e cmEngine) (any, error) {
		var res sandbox.PolicyResult
		var err error
		if show {
			res.Allow, err = sandbox.Policy(ctx, e, name)
		} else {
			res, err = sandbox.UpdatePolicy(ctx, e, name, c)
		}
		if res.Allow == nil {
			res.Allow = []string{}
		}
		return sandboxPolicyResult{Name: name, Allow: res.Allow, Kept: res.Kept}, err
	})
}

var sandboxEgressTools = []cmTool{
	{name: "sax_cm_sandbox_logs", desc: "A sandbox's egress decisions as JSON, oldest first: time, action (allow, credential, deny, error), " +
		"method, target host:port and reason. Use it to see what a sandboxed agent tried to reach and what was refused.",
		props: props("name", stringProp("Sandbox name"),
			"tail", intProp("The last N decisions (default 100, max 1000)")),
		required: []string{"name"}, run: cmSandboxLogs},
	{name: "sax_cm_sandbox_policy", desc: "Show or change a running sandbox's egress allow-list. With no add, remove or set it returns the list. " +
		"Changes apply to new connections at once; hosts with a credential stay allowed (listed in kept). Rules may name presets (@npm, @pypi, @github...).",
		props: props("name", stringProp("Sandbox name"),
			"add", arrayProp("Rules to allow"),
			"remove", arrayProp("Rules to take off the list"),
			"set", arrayProp("Replace the whole list (an empty array denies everything but the credential hosts)")),
		required: []string{"name"}, run: cmSandboxPolicy},
}
