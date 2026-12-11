package containers

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/moby/buildkit/frontend/dockerfile/instructions"
	"github.com/moby/buildkit/frontend/dockerfile/parser"
	"github.com/moby/buildkit/frontend/dockerfile/shell"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
)

// validCommitCommands are the instructions docker commit --change takes.
var validCommitCommands = map[string]bool{
	"cmd": true, "entrypoint": true, "healthcheck": true, "env": true, "expose": true, "label": true,
	"onbuild": true, "stopsignal": true, "user": true, "volume": true, "workdir": true,
}

var defaultShell = []string{"/bin/sh", "-c"}

// applyChanges is dockerd's BuildFromConfig: Dockerfile instructions
// applied to a copy of cfg, with $VAR expanded from its environment.
func applyChanges(cfg container.Config, changes []string) (container.Config, error) {
	out := cloneConfig(cfg)
	if len(changes) == 0 {
		return out, nil
	}
	df, err := parser.Parse(strings.NewReader(strings.Join(changes, "\n")))
	if err != nil {
		return container.Config{}, err
	}
	var cmds []instructions.Command
	for _, n := range df.AST.Children {
		if !validCommitCommands[strings.ToLower(n.Value)] {
			return container.Config{}, fmt.Errorf("%s is not a valid change command", n.Value)
		}
		c, err := instructions.ParseCommand(n)
		if err != nil {
			return container.Config{}, err
		}
		cmds = append(cmds, c)
	}
	d := changeState{cfg: &out, lex: shell.NewLex(df.EscapeToken)}
	for _, c := range cmds {
		if err := d.apply(c); err != nil {
			return container.Config{}, err
		}
	}
	return out, nil
}

type changeState struct {
	cfg    *container.Config
	lex    *shell.Lex
	cmdSet bool // a CMD came before: ENTRYPOINT keeps it
}

func (d *changeState) apply(c instructions.Command) error {
	envs := shell.EnvsFromSlice(d.cfg.Env)
	if ex, ok := c.(instructions.SupportsSingleWordExpansion); ok {
		err := ex.Expand(func(word string) (string, error) {
			w, _, err := d.lex.ProcessWord(word, envs)
			return w, err
		})
		if err != nil {
			return err
		}
	}
	switch c := c.(type) {
	case *instructions.EnvCommand:
		for _, kv := range c.Env {
			d.cfg.Env = setEnv(d.cfg.Env, kv.Key, kv.Value)
		}
	case *instructions.LabelCommand:
		if d.cfg.Labels == nil {
			d.cfg.Labels = map[string]string{}
		}
		for _, kv := range c.Labels {
			d.cfg.Labels[kv.Key] = kv.Value
		}
	case *instructions.OnbuildCommand:
		d.cfg.OnBuild = append(d.cfg.OnBuild, c.Expression)
	case *instructions.WorkdirCommand:
		return d.workdir(c.Path)
	case *instructions.CmdCommand:
		d.cfg.Cmd, d.cfg.ArgsEscaped = d.cmdLine(c.ShellDependantCmdLine), false //nolint:staticcheck // Windows-only field; dockerd clears it on Linux
		d.cmdSet = d.cmdSet || len(c.CmdLine) != 0
	case *instructions.EntrypointCommand:
		d.cfg.Entrypoint, d.cfg.ArgsEscaped = d.cmdLine(c.ShellDependantCmdLine), false //nolint:staticcheck // as for CMD
		if !d.cmdSet {
			d.cfg.Cmd = nil
		}
	case *instructions.HealthCheckCommand:
		d.cfg.Healthcheck = healthOf(c)
	case *instructions.ExposeCommand:
		return d.expose(c.Ports, envs)
	case *instructions.UserCommand:
		d.cfg.User = c.User
	case *instructions.VolumeCommand:
		return d.volumes(c.Volumes)
	case *instructions.StopSignalCommand:
		if _, err := parseSignal(c.Signal, syscall.SIGTERM); err != nil {
			return err
		}
		d.cfg.StopSignal = c.Signal
	default:
		return fmt.Errorf("unsupported change %s", c.Name())
	}
	return nil
}

// cmdLine is the exec form as given, or the shell form run by the shell.
func (d *changeState) cmdLine(c instructions.ShellDependantCmdLine) []string {
	if !c.PrependShell {
		return slices.Clone(c.CmdLine)
	}
	sh := d.cfg.Shell
	if len(sh) == 0 {
		sh = defaultShell
	}
	return append(slices.Clone(sh), c.CmdLine...)
}

func (d *changeState) workdir(p string) error {
	if p == "" {
		return errors.New("cannot normalize nothing")
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join("/", d.cfg.WorkingDir, p)
	}
	d.cfg.WorkingDir = filepath.Clean(p)
	return nil
}

// expose is the one instruction with word-to-words expansion: P="80 443"
// exposes both.
func (d *changeState) expose(specs []string, envs shell.EnvGetter) error {
	if d.cfg.ExposedPorts == nil {
		d.cfg.ExposedPorts = network.PortSet{}
	}
	for _, s := range specs {
		words, err := d.lex.ProcessWords(s, envs)
		if err != nil {
			return err
		}
		for _, w := range words {
			pr, err := network.ParsePortRange(w)
			if err != nil {
				return fmt.Errorf("invalid containerPort: %s: %w", w, err)
			}
			for p := range pr.All() {
				d.cfg.ExposedPorts[p] = struct{}{}
			}
		}
	}
	return nil
}

func (d *changeState) volumes(vs []string) error {
	if d.cfg.Volumes == nil {
		d.cfg.Volumes = map[string]struct{}{}
	}
	for _, v := range vs {
		if v == "" {
			return errors.New("VOLUME specified can not be an empty string")
		}
		d.cfg.Volumes[v] = struct{}{}
	}
	return nil
}

func healthOf(c *instructions.HealthCheckCommand) *container.HealthConfig {
	h := c.Health
	if h == nil {
		return nil
	}
	return &container.HealthConfig{Test: slices.Clone(h.Test), Interval: h.Interval, Timeout: h.Timeout,
		StartPeriod: h.StartPeriod, StartInterval: h.StartInterval, Retries: h.Retries}
}

// setEnv replaces key's entry in env, or appends it; env is not changed.
func setEnv(env []string, key, value string) []string {
	out := slices.Clone(env)
	for i, e := range out {
		if k, _, _ := strings.Cut(e, "="); shell.EqualEnvKeys(k, key) {
			out[i] = key + "=" + value
			return out
		}
	}
	return append(out, key+"="+value)
}

// mergeCommitConfig is dockerd's merge: the commit's config, completed
// from the container's where it says nothing. Neither input is changed.
func mergeCommitConfig(user, ctr container.Config) container.Config {
	out := cloneConfig(user)
	if out.User == "" {
		out.User = ctr.User
	}
	if len(out.ExposedPorts) == 0 {
		out.ExposedPorts = maps.Clone(ctr.ExposedPorts)
	} else {
		for p := range ctr.ExposedPorts {
			out.ExposedPorts[p] = struct{}{}
		}
	}
	if len(out.Env) == 0 {
		out.Env = slices.Clone(ctr.Env)
	} else {
		for _, e := range ctr.Env {
			k, _, _ := strings.Cut(e, "=")
			if !slices.ContainsFunc(out.Env, func(u string) bool { uk, _, _ := strings.Cut(u, "="); return uk == k }) {
				out.Env = append(out.Env, e)
			}
		}
	}
	if out.Labels == nil {
		out.Labels = map[string]string{}
	}
	for k, v := range ctr.Labels {
		if _, ok := out.Labels[k]; !ok {
			out.Labels[k] = v
		}
	}
	if len(out.Entrypoint) == 0 {
		if len(out.Cmd) == 0 {
			out.Cmd = slices.Clone(ctr.Cmd)
		}
		if out.Entrypoint == nil {
			out.Entrypoint = slices.Clone(ctr.Entrypoint)
		}
	}
	out.Healthcheck = mergeCommitHealth(out.Healthcheck, ctr.Healthcheck)
	if out.WorkingDir == "" {
		out.WorkingDir = ctr.WorkingDir
	}
	if len(out.Volumes) == 0 {
		out.Volumes = maps.Clone(ctr.Volumes)
	} else {
		maps.Copy(out.Volumes, ctr.Volumes)
	}
	if out.StopSignal == "" {
		out.StopSignal = ctr.StopSignal
	}
	return out
}

func mergeCommitHealth(user, ctr *container.HealthConfig) *container.HealthConfig {
	if ctr == nil {
		return user
	}
	if user == nil {
		h := *ctr
		h.Test = slices.Clone(ctr.Test)
		return &h
	}
	h := *user
	if len(h.Test) == 0 {
		h.Test = slices.Clone(ctr.Test)
	}
	if h.Interval == 0 {
		h.Interval = ctr.Interval
	}
	if h.Timeout == 0 {
		h.Timeout = ctr.Timeout
	}
	if h.StartPeriod == 0 {
		h.StartPeriod = ctr.StartPeriod
	}
	if h.StartInterval == 0 {
		h.StartInterval = ctr.StartInterval
	}
	if h.Retries == 0 {
		h.Retries = ctr.Retries
	}
	return &h
}

// cloneConfig copies the slices and maps a commit changes.
func cloneConfig(c container.Config) container.Config {
	c.Env, c.Cmd, c.Entrypoint = slices.Clone(c.Env), slices.Clone(c.Cmd), slices.Clone(c.Entrypoint)
	c.OnBuild, c.Shell = slices.Clone(c.OnBuild), slices.Clone(c.Shell)
	c.Labels, c.Volumes, c.ExposedPorts = maps.Clone(c.Labels), maps.Clone(c.Volumes), maps.Clone(c.ExposedPorts)
	if c.Healthcheck != nil {
		h := *c.Healthcheck
		h.Test = slices.Clone(h.Test)
		c.Healthcheck = &h
	}
	return c
}
