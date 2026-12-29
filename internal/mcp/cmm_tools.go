package mcp

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/compose-spec/compose-go/v2/types"
	"github.com/moby/moby/client"

	"github.com/asc/sax/internal/cmm"
	"github.com/asc/sax/internal/regauth"
)

// docker compose's labels, which sax cmm writes too.
const (
	composeProjectLabel = "com.docker.compose.project"
	composeServiceLabel = "com.docker.compose.service"
	composeNumberLabel  = "com.docker.compose.container-number"
	composeOneoffLabel  = "com.docker.compose.oneoff"
)

// cmmProject is a loaded compose project connected to its machine; Out
// collects the runner's progress lines (bounded).
type cmmProject struct {
	runner *cmm.Runner
	out    *boundedBuffer
	engine cmEngine
}

// loadOptions reads the compose project arguments (sax cmm's -f, -p,
// --profile, --env-file, --project-directory).
func loadOptions(a toolArgs, services []string) cmm.LoadOptions {
	return cmm.LoadOptions{Files: a.strs("file"), Name: a.str("project_name"), Profiles: a.strs("profile"),
		EnvFiles: a.strs("env_file"), WorkingDir: a.str("project_directory"), Services: services}
}

// withProject loads the project, connects to the machine and runs fn.
func withProject(ctx context.Context, a toolArgs, services []string, fn func(p cmmProject) (any, error)) (any, error) {
	proj, err := cmm.Load(ctx, loadOptions(a, services))
	if err != nil {
		return nil, err
	}
	return withEngine(a, func(e cmEngine) (any, error) {
		out := newBoundedBuffer()
		r := &cmm.Runner{Engine: e, Project: proj, Out: out, Builder: cmmBuilder(a.machineName(), out),
			Auth: regauth.PullAuthFunc()}
		return fn(cmmProject{runner: r, out: out, engine: e})
	})
}

// serviceInfo is a compose container as the sax_cmm_* tools report it.
type serviceInfo struct {
	containerInfo
	Number int `json:"number,omitempty"`
}

// projectContainers are the project's (not one-off) containers, sorted by
// service and number.
func projectContainers(ctx context.Context, e cmEngine, project string, all bool, services []string) ([]serviceInfo, error) {
	f := client.Filters{}.Add("label", composeProjectLabel+"="+project).Add("label", composeOneoffLabel+"=False")
	res, err := e.ContainerList(ctx, client.ContainerListOptions{All: all, Filters: f})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	want := map[string]bool{}
	for _, s := range services {
		want[s] = true
	}
	out := []serviceInfo{}
	for _, c := range res.Items {
		if len(want) > 0 && !want[c.Labels[composeServiceLabel]] {
			continue
		}
		n, _ := strconv.Atoi(c.Labels[composeNumberLabel])
		out = append(out, serviceInfo{containerInfo: toContainerInfo(c), Number: n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Service != out[j].Service {
			return out[i].Service < out[j].Service
		}
		return out[i].Number < out[j].Number
	})
	return out, nil
}

// projectResult is the answer of the sax_cmm_* tools that change a project.
type projectResult struct {
	Project    string        `json:"project"`
	Output     string        `json:"output"`
	Truncated  bool          `json:"truncated,omitempty"`
	Containers []serviceInfo `json:"containers"`
}

// report is the project's state after an operation.
func (p cmmProject) report(ctx context.Context, all bool) (projectResult, error) {
	cs, err := projectContainers(ctx, p.engine, p.runner.Project.Name, all, nil)
	if err != nil {
		return projectResult{}, err
	}
	return projectResult{Project: p.runner.Project.Name, Output: p.out.String(), Truncated: p.out.Truncated(), Containers: cs}, nil
}

func upOptions(a toolArgs) (cmm.UpOptions, error) {
	o := cmm.UpOptions{ForceRecreate: a.boolean("force_recreate"), NoRecreate: a.boolean("no_recreate"),
		RemoveOrphans: a.boolean("remove_orphans"), Pull: a.str("pull"), Build: a.boolean("build"),
		NoBuild: a.boolean("no_build"), Wait: a.boolean("wait")}
	if o.Wait {
		o.WaitTimeout = time.Duration(a.integer("wait_timeout", 0)) * time.Second
	}
	switch {
	case o.ForceRecreate && o.NoRecreate:
		return o, fmt.Errorf("force_recreate and no_recreate are incompatible")
	case o.Build && o.NoBuild:
		return o, fmt.Errorf("build and no_build are incompatible")
	case !cmm.ValidPull(o.Pull):
		return o, fmt.Errorf("invalid pull %q", o.Pull)
	}
	return o, nil
}

func cmmUp(ctx context.Context, a toolArgs) (any, error) {
	o, err := upOptions(a)
	if err != nil {
		return nil, err
	}
	return withProject(ctx, a, a.strs("services"), func(p cmmProject) (any, error) {
		if err := p.runner.Up(ctx, o); err != nil {
			return nil, fmt.Errorf("%w\n%s", err, p.out.String())
		}
		return p.report(ctx, true)
	})
}

func cmmDown(ctx context.Context, a toolArgs) (any, error) {
	return withProject(ctx, a, nil, func(p cmmProject) (any, error) {
		if err := p.runner.Down(ctx, cmm.DownOptions{Volumes: a.boolean("volumes"), RemoveOrphans: a.boolean("remove_orphans")}); err != nil {
			return nil, fmt.Errorf("%w\n%s", err, p.out.String())
		}
		return p.report(ctx, true)
	})
}

func cmmPs(ctx context.Context, a toolArgs) (any, error) {
	return withProject(ctx, a, nil, func(p cmmProject) (any, error) {
		return projectContainers(ctx, p.engine, p.runner.Project.Name, a.boolean("all"), a.strs("services"))
	})
}

func cmmLogs(ctx context.Context, a toolArgs) (any, error) {
	return withProject(ctx, a, nil, func(p cmmProject) (any, error) {
		buf := newBoundedBuffer()
		o := cmm.LogsOptions{Tail: strconv.Itoa(a.lines()), Timestamps: a.boolean("timestamps"), Services: a.strs("services")}
		if err := p.runner.Logs(ctx, buf, o); err != nil {
			return nil, err
		}
		return logsResult{Project: p.runner.Project.Name, Lines: a.lines(), Logs: buf.String(), Truncated: buf.Truncated()}, nil
	})
}

// cmmLifecycle is restart, stop, start or pull of the project's services.
func cmmLifecycle(verb string) func(ctx context.Context, a toolArgs) (any, error) {
	return func(ctx context.Context, a toolArgs) (any, error) {
		return withProject(ctx, a, nil, func(p cmmProject) (any, error) {
			services := a.strs("services")
			var err error
			switch verb {
			case "restart":
				err = p.runner.Restart(ctx, services)
			case "stop":
				err = p.runner.Stop(ctx, services)
			case "start":
				err = p.runner.Start(ctx, services)
			default:
				err = p.runner.Pull(ctx, services)
			}
			if err != nil {
				return nil, fmt.Errorf("%w\n%s", err, p.out.String())
			}
			return p.report(ctx, true)
		})
	}
}

func cmmExec(ctx context.Context, a toolArgs) (any, error) {
	return withProject(ctx, a, nil, func(p cmmProject) (any, error) {
		id, err := serviceReplica(ctx, p, a.str("service"), a.integer("index", 1))
		if err != nil {
			return nil, err
		}
		return execCapture(ctx, p.engine, id, execOptions(a), a)
	})
}

// serviceReplica is the id of a service's running container number n.
func serviceReplica(ctx context.Context, p cmmProject, service string, n int) (string, error) {
	if _, err := p.runner.Project.GetService(service); err != nil {
		return "", err
	}
	cs, err := projectContainers(ctx, p.engine, p.runner.Project.Name, true, []string{service})
	if err != nil {
		return "", err
	}
	for _, c := range cs {
		if c.Number == n {
			if c.State != "running" {
				return "", fmt.Errorf("container %s is not running", c.Name)
			}
			return c.ID, nil
		}
	}
	return "", fmt.Errorf("service %q is not running", service)
}

// configResult is sax_cmm_config's answer.
type configResult struct {
	Project   string   `json:"project"`
	Directory string   `json:"directory"`
	Services  []string `json:"services"`
	YAML      string   `json:"yaml,omitempty"`
	Truncated bool     `json:"truncated,omitempty"`
}

func cmmConfig(ctx context.Context, a toolArgs) (any, error) {
	p, err := cmm.Load(ctx, loadOptions(a, nil))
	if err != nil {
		return nil, err
	}
	res := configResult{Project: p.Name, Directory: p.WorkingDir, Services: p.ServiceNames()}
	sort.Strings(res.Services)
	if a.boolean("services_only") {
		return res, nil
	}
	return withYAML(p, res)
}

func withYAML(p *types.Project, res configResult) (configResult, error) {
	b, err := p.MarshalYAML()
	if err != nil {
		return res, fmt.Errorf("render project: %w", err)
	}
	if len(b) > maxOutputBytes {
		b, res.Truncated = b[:maxOutputBytes], true
	}
	res.YAML = string(b)
	return res, nil
}

// projectProps are the compose project arguments, plus extra ones.
func projectProps(kv ...interface{}) map[string]interface{} {
	base := []interface{}{
		"file", arrayProp("Compose files (default: compose.yaml and its overrides in project_directory)"),
		"project_name", stringProp("Project name (default: from the files or the directory)"),
		"project_directory", stringProp("Project directory (default: the server's working directory)"),
		"profile", arrayProp("Profiles to enable"),
		"env_file", arrayProp("Env files"),
	}
	return props(append(base, kv...)...)
}

var servicesProp = arrayProp("Only these services (default: all)")

var cmmTools = []cmTool{
	{name: "sax_cmm_up", desc: "Create or update a compose project on a sax machine, detached (sax cmm up -d). " +
		"Returns the progress lines and every container's state and ports.",
		props: projectProps("services", servicesProp, "build", boolProp("Build images first"), "no_build", boolProp("Never build"),
			"pull", stringProp("always, missing (default) or never"), "force_recreate", boolProp("Recreate even if unchanged"),
			"no_recreate", boolProp("Keep existing containers"), "remove_orphans", boolProp("Remove containers of services no longer in the file"),
			"wait", boolProp("Wait until services are running/healthy"), "wait_timeout", intProp("Seconds for wait")),
		timeout: longCMTimeout, run: cmmUp},
	{name: "sax_cmm_down", desc: "Stop and remove a compose project's containers and networks (sax cmm down); volumes too with volumes.",
		props:   projectProps("volumes", boolProp("Also remove named and anonymous volumes"), "remove_orphans", boolProp("Also remove orphans")),
		timeout: longCMTimeout, run: cmmDown},
	{name: "sax_cmm_ps", desc: "List a compose project's containers as JSON: service, number, id, name, state, ports.",
		props: projectProps("all", boolProp("Include stopped containers"), "services", servicesProp), run: cmmPs},
	{name: "sax_cmm_logs", desc: fmt.Sprintf("The last lines of a compose project's logs, prefixed by container (default %d per container, max %d). Not a stream.",
		defaultLogLines, maxLogLines),
		props: projectProps("services", servicesProp, "lines", intProp("Lines per container"), "timestamps", boolProp("Show timestamps")),
		run:   cmmLogs},
	{name: "sax_cmm_restart", desc: "Restart a compose project's services; returns their state.",
		props: projectProps("services", servicesProp), timeout: longCMTimeout, run: cmmLifecycle("restart")},
	{name: "sax_cmm_stop", desc: "Stop a compose project's services without removing them.",
		props: projectProps("services", servicesProp), timeout: longCMTimeout, run: cmmLifecycle("stop")},
	{name: "sax_cmm_start", desc: "Start a compose project's stopped services.",
		props: projectProps("services", servicesProp), timeout: longCMTimeout, run: cmmLifecycle("start")},
	{name: "sax_cmm_pull", desc: "Pull a compose project's images.",
		props: projectProps("services", servicesProp), timeout: longCMTimeout, run: cmmLifecycle("pull")},
	{name: "sax_cmm_exec", desc: "Run a command in a compose service's running container (no TTY) and return exit_code, stdout and stderr (bounded).",
		props: projectProps("service", stringProp("Service name"), "cmd", arrayProp("Command and arguments"),
			"index", intProp("Replica number (default 1)"), "env", arrayProp("KEY=VALUE entries"), "user", stringProp("User[:group]"),
			"workdir", stringProp("Working directory"), "timeout", intProp(fmt.Sprintf("Seconds (default %d, max %d)", defaultRunWait, maxRunWait))),
		required: []string{"service", "cmd"}, timeout: (maxRunWait + 60) * time.Second, run: cmmExec},
	{name: "sax_cmm_config", desc: "The resolved compose project (sax cmm config): name, directory, services and the YAML (bounded).",
		props: projectProps("services_only", boolProp("Only the service names")), run: cmmConfig},
}

// registerCM registers the sax_cm_* and sax_cmm_* tools.
func registerCM(s *Server) {
	for _, group := range [][]cmTool{machineTools, resourceTools, containerTools, runTools, sandboxTools, imageTools, cmmTools} {
		registerCMTools(s, group)
	}
}
