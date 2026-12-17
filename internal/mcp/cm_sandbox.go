package mcp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/asc/sax/internal/claudelogin"
	"github.com/asc/sax/internal/sandbox"
)

// Tests replace these: the sandbox workspace rules and the default
// workspace (the server's working directory).
var (
	sandboxWorkspaceEnv = sandbox.CurrentWorkspaceEnv
	workingDir          = os.Getwd
	lookupEnv           = os.LookupEnv
	claudeHost          = claudelogin.DefaultHost
)

// resolveEnv takes a bare KEY from this process's environment and drops
// it when unset, as sax cm sandbox run -e does.
func resolveEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if strings.Contains(kv, "=") {
			out = append(out, kv)
		} else if v, ok := lookupEnv(kv); ok {
			out = append(out, kv+"="+v)
		}
	}
	return out
}

// noCredFiles refuses file: credential sources in MCP calls: the caller
// is an agent, and a file it names would go to a host it names.
func noCredFiles(string) ([]byte, error) {
	return nil, errors.New("an MCP call takes credentials from env: only")
}

// sandboxOptions reads sax_cm_sandbox_run's arguments as sax cm sandbox
// run reads its flags, with the same workspace checks.
func sandboxOptions(a toolArgs) (sandbox.Options, error) {
	o := sandbox.Options{Name: a.str("name"), Image: a.str("image"), Cmd: a.strs("cmd"), Allow: a.strs("allow"),
		Env: resolveEnv(a.strs("env")), User: a.str("user"), Detach: a.boolOr("detach", true), Rm: a.boolean("rm")}
	var err error
	if o.Allow, err = sandbox.ExpandRules(append(o.Allow, sandbox.PresetRules(a.strs("allow_preset"))...)); err != nil {
		return o, err
	}
	o.VM = a.boolean("vm")
	for _, spec := range a.strs("creds") {
		// env: only: an agent mustn't send the server's files to a host
		c, err := sandbox.ParseCred(spec, lookupEnv, noCredFiles)
		if err != nil {
			return o, err
		}
		o.Creds = append(o.Creds, c)
	}
	if a.boolean("claude") {
		// the token goes to the engine's proxy, never to the sandbox
		l, err := claudelogin.Find(claudeHost())
		if err != nil {
			return o, err
		}
		if o, err = claudelogin.Setup(l).Apply(o); err != nil {
			return o, err
		}
	}
	if o.Rm && o.Detach {
		return o, errors.New("rm needs detach false: remove a detached sandbox with sax_cm_sandbox_rm")
	}
	cwd, err := workingDir()
	if err != nil {
		return o, err
	}
	if !a.boolean("no_workspace") {
		dir := a.str("workspace")
		if dir == "" {
			dir = cwd
		}
		ws, err := sandbox.Workspace(dir, sandboxWorkspaceEnv(), a.boolean("unsafe_workspace"))
		if err != nil {
			return o, err
		}
		o.Workspace = ws
	}
	if o.Name == "" {
		o.Name = sandbox.DefaultName(cwd)
		if o.Workspace != "" {
			o.Name = sandbox.DefaultName(o.Workspace)
		}
	}
	return o, sandbox.ValidName(o.Name)
}

// sandboxRunResult is sax_cm_sandbox_run's answer.
type sandboxRunResult struct {
	Name      string   `json:"name"`
	Image     string   `json:"image"`
	Workspace string   `json:"workspace,omitempty"`
	Allow     []string `json:"allow"`
	State     string   `json:"state"`
	ExitCode  *int     `json:"exit_code,omitempty"`
	Stdout    string   `json:"stdout,omitempty"`
	Stderr    string   `json:"stderr,omitempty"`
	Truncated bool     `json:"truncated,omitempty"`
	Removed   bool     `json:"removed,omitempty"`
}

func cmSandboxRun(ctx context.Context, a toolArgs) (any, error) {
	o, err := sandboxOptions(a)
	if err != nil {
		return nil, err
	}
	return withEngine(a, func(e cmEngine) (any, error) {
		res := sandboxRunResult{Name: o.Name, Image: o.Image, Workspace: o.Workspace, Allow: append([]string{}, o.Allow...)}
		stdout, stderr := newBoundedBuffer(), newBoundedBuffer()
		if o.Detach {
			if _, err := sandbox.Run(ctx, e, o, nil, stdout, stderr); err != nil {
				return nil, err
			}
			res.State = "running"
			return res, nil
		}
		rctx, cancel := context.WithTimeout(ctx, a.waitSeconds())
		defer cancel()
		code, err := sandbox.Run(rctx, e, o, nil, stdout, stderr)
		if err != nil {
			if rctx.Err() != nil {
				return nil, fmt.Errorf("sandbox %s: timed out after %v: %w", o.Name, a.waitSeconds(), err)
			}
			return nil, err
		}
		res.State, res.ExitCode, res.Removed = "exited", &code, o.Rm
		res.Stdout, res.Stderr, res.Truncated = stdout.String(), stderr.String(), stdout.Truncated() || stderr.Truncated()
		return res, nil
	})
}

// sandboxInfo is a sandbox as sax_cm_sandbox_list reports it.
type sandboxInfo struct {
	Name      string `json:"name"`
	Image     string `json:"image"`
	State     string `json:"state"`
	Workspace string `json:"workspace,omitempty"`
}

func cmSandboxList(ctx context.Context, a toolArgs) (any, error) {
	return withEngine(a, func(e cmEngine) (any, error) {
		list, err := sandbox.List(ctx, e)
		if err != nil {
			return nil, err
		}
		out := make([]sandboxInfo, 0, len(list))
		for _, s := range list {
			out = append(out, sandboxInfo{Name: s.Name, Image: s.Image, State: s.State, Workspace: s.Workspace})
		}
		return out, nil
	})
}

func cmSandboxRm(ctx context.Context, a toolArgs) (any, error) {
	return withEngine(a, func(e cmEngine) (any, error) {
		out := removed{Removed: []string{}}
		for _, name := range a.strs("name") {
			if err := sandbox.Remove(ctx, e, name); err != nil {
				return out, err
			}
			out.Removed = append(out.Removed, name)
		}
		return out, nil
	})
}

var sandboxTools = append([]cmTool{
	{name: "sax_cm_sandbox_run", desc: "Run an agent sandbox (sax cm sandbox run): a container whose only way out is an egress proxy " +
		"allowing just the allow rules (none: no network), with the workspace mounted at the same path. Detached by default; " +
		"with detach false it waits (bounded) and returns exit_code, stdout and stderr.",
		props: props(
			"image", stringProp("Image to run"),
			"cmd", arrayProp("Command and arguments (default: the image's)"),
			"name", stringProp("Sandbox name (default sandbox-<workspace directory>)"),
			"allow", arrayProp("Egress rules: example.com, *.example.com, 10.0.0.0/8 or an address, optional :port, or * for every public host"),
			"allow_preset", arrayProp("Presets of hosts to allow: "+sandbox.PresetNames()+
				"; image: the presets an agent image (sax_cm_image_build) says its tools need"),
			"vm", boolProp("Run the sandbox in its own VM (isolation vm), where the engine has saxvm"),
			"creds", arrayProp("Credentials the engine's proxy adds, never seen by the sandbox: HOST[:PORT]=env:NAME "+
				"(from the server's environment; file: sources are refused here), optional ,header=NAME and ,scheme=WORD (default Authorization: Bearer). HOST is allowed too"),
			"claude", boolProp("Sign Claude Code in with this machine's Claude login: the proxy adds the token to api.anthropic.com, "+
				"the sandbox only gets a placeholder (CLAUDE_CODE_OAUTH_TOKEN), Claude Code's hosts and onboarding done"),
			"workspace", stringProp("Directory mounted at the same path (default: the server's working directory)"),
			"no_workspace", boolProp("Mount no workspace"),
			"unsafe_workspace", boolProp("Allow /, $HOME or directories holding engine sockets as the workspace"),
			"env", arrayProp("KEY=VALUE entries (a bare KEY is taken from the server's environment)"),
			"user", stringProp("User[:group]"),
			"detach", boolProp("Return once started (default true)"),
			"rm", boolProp("With detach false: remove the sandbox when it exits"),
			"timeout", intProp(fmt.Sprintf("With detach false: seconds to wait (default %d, max %d)", defaultRunWait, maxRunWait)),
		),
		required: []string{"image"}, timeout: longCMTimeout + maxRunWait*time.Second, run: cmSandboxRun},
	{name: "sax_cm_sandbox_list", desc: "List agent sandboxes as JSON: name, image, state, workspace.",
		props: props(), run: cmSandboxList},
	{name: "sax_cm_sandbox_rm", desc: "Remove (delete) sandboxes by name: the container (forcibly) and its network. " +
		"Containers sax did not make as sandboxes are refused.",
		props: props("name", arrayProp("Sandbox names")), required: []string{"name"}, run: cmSandboxRm},
}, sandboxEgressTools...)
