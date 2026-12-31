//go:build !sax_core && !sax_cm && !sax_vm

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/asc/sax/internal/cmm"
	"github.com/asc/sax/internal/machine"
	"github.com/asc/sax/internal/regauth"
)

const cmmUsage = `usage: sax cmm [-f FILE]... [-p NAME] [--profile P]... [--env-file F]...
               [--project-directory DIR] [--machine NAME] COMMAND [ARGS]

Compose on a sax machine (compose.yaml, as docker compose reads it).

commands:
  up [-d] [--view|--net] [--build|--no-build] [--wait [--wait-timeout S]] [--force-recreate] [--no-recreate]
     [--remove-orphans] [--pull always|missing|never] [--rollout [--rollout-timeout S] [--min-ready S]] [SERVICE...]
     --rollout: update changed services with no downtime: a new container starts beside the old,
     and once healthy (or running --min-ready S without a healthcheck, default 5) it takes over
     the old one's published ports, then the old one stops; if it fails, the old one keeps
     serving. Services writing a volume or bind mount are updated stop-first unless
     deploy.update_config.order is start-first.
  view [-a|-d]        a sax session with one tab per service: its URLs, then its logs
  net [-a|-d]         the same as a sax net project: http://<svc>.<project>.localhost:7480
  build [--no-cache] [--pull] [-q] [SERVICE...]
  run [--rm] [-d] [-T] [--no-deps] [--service-ports] [--name N] [--entrypoint E]
      [-e K=V] [-u USER] [-w DIR] SERVICE [COMMAND [ARGS...]]
  down [-v] [--remove-orphans]
  ps [-a] [-q] [SERVICE...]
  logs [-f] [-t] [-n N] [--no-log-prefix] [SERVICE...]
  exec [-T] [-d] [-u USER] [-w DIR] [-e K=V] [--index N] SERVICE COMMAND [ARGS...]
  restart | stop | start | pull [SERVICE...]
  config [--services]
  systemd [--user] [-o DIR] [--backup daily|hourly|weekly|ONCALENDAR [--backup-dir DIR] [--keep N]]
                     a systemd unit that brings the project up at boot (--user: a user
                     unit, on the rootless engine); --backup adds a .service and .timer
                     that run backup on that schedule (Persistent=true)
  backup [-o DIR] [--keep N] [--no-pause]
                     every named volume to DIR/<project>/<volume>-<UTC time>.tar.gz
                     (DIR: backups/ in the project directory), keeping the newest N
                     of each (default 7, 0: all); running containers that mount a
                     volume are paused while it is read
  restore [--replace] VOLUME FILE
                     fill a volume (compose name or full name) from a backup; refused
                     while the project runs, and into a volume with data unless --replace

On a sax k cluster (--k): up, down, ps, config and view take --k [--kubeconfig FILE]
[--context NAME] [-n NAMESPACE] (default: sax k's kubeconfig and its namespace).
  up --k [--remove-orphans] [SERVICE...]
                     convert the project and apply it: a Deployment per service
                     (deploy.replicas, environment, command/entrypoint, healthcheck as
                     a readiness probe, deploy.resources), a Service for its ports
                     (NodePort when published; a published port in 30000-32767 is
                     kept), a claim (local-path, 1Gi or x-sax-k.size) per named
                     volume, ConfigMaps and Secrets for configs and secrets;
                     x-sax-k.runtime: vm runs a service in micro-VMs. Bind mounts are
                     refused (the files are not on the nodes), depends_on is ignored.
                     An object of the same name another project owns is never taken.
  down --k [-v]      delete the project's objects (-v: its claims, and their data, too)
  ps --k [-q] [SERVICE...]
                     the project's pods
  config --k         the objects up --k applies, as YAML
  view --k [--exec] [-a|-d]
                     a sax session with a tab per pod following its logs (--exec: a shell)

Objects carry docker compose's labels, so docker compose (DOCKER_HOST set
to the machine, or sax cm context) sees the same projects.`

// cmmGlobal are the project flags before the command.
type cmmGlobal struct {
	load    cmm.LoadOptions
	machine string
}

func parseCMMGlobal(args []string) (cmmGlobal, []string, error) {
	var g cmmGlobal
	fs := flag.NewFlagSet("cmm", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var files, profiles, envFiles multiFlag
	fs.Var(&files, "f", "compose file")
	fs.Var(&files, "file", "compose file")
	fs.Var(&profiles, "profile", "profile")
	fs.Var(&envFiles, "env-file", "env file")
	fs.StringVar(&g.load.Name, "p", "", "project name")
	fs.StringVar(&g.load.Name, "project-name", "", "project name")
	fs.StringVar(&g.load.WorkingDir, "project-directory", "", "project directory")
	fs.StringVar(&g.machine, "machine", machine.DefaultName, "sax machine")
	if err := fs.Parse(args); err != nil {
		return g, nil, err
	}
	g.load.Files, g.load.Profiles, g.load.EnvFiles = files, profiles, envFiles
	return g, fs.Args(), nil
}

func doCMM(args []string) {
	os.Exit(runCMM(args, os.Stdout, os.Stderr))
}

func runCMM(args []string, out, errOut io.Writer) int {
	g, rest, err := parseCMMGlobal(args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(out, cmmUsage)
		return 0
	}
	if err != nil || len(rest) == 0 {
		fmt.Fprintln(errOut, cmmUsage)
		return 2
	}
	cmd, cmdArgs := rest[0], rest[1:]
	if cmd == "help" || cmd == "-h" || cmd == "--help" {
		fmt.Fprintln(out, cmmUsage)
		return 0
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := cmmCommand(ctx, g, cmd, cmdArgs, out); err != nil {
		var usage usageError
		var exit exitCodeError
		if errors.As(err, &exit) {
			return exit.code
		}
		if errors.As(err, &usage) {
			fmt.Fprintf(errOut, "sax cmm %s: %v\n%s\n", cmd, err, cmmUsage)
			return 2
		}
		fmt.Fprintln(errOut, "sax cmm:", err)
		return 1
	}
	return 0
}

func cmmCommand(ctx context.Context, g cmmGlobal, cmd string, args []string, out io.Writer) error {
	if wantsCluster(cmd, args) {
		return cmmK(ctx, g, cmd, args, out)
	}
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	switch cmd {
	case "systemd":
		return cmmSystemd(ctx, g, fs, args, out)
	case "backup":
		return cmmBackup(ctx, g, fs, args, out)
	case "restore":
		return cmmRestore(ctx, g, fs, args, out)
	case "config":
		services := fs.Bool("services", false, "")
		if err := parseNoArgs(fs, args); err != nil {
			return err
		}
		return cmmConfig(ctx, g, *services, out)
	case "up":
		var o cmm.UpOptions
		detach := fs.Bool("d", false, "")
		fs.BoolVar(detach, "detach", false, "")
		fs.BoolVar(&o.ForceRecreate, "force-recreate", false, "")
		fs.BoolVar(&o.NoRecreate, "no-recreate", false, "")
		fs.BoolVar(&o.RemoveOrphans, "remove-orphans", false, "")
		fs.StringVar(&o.Pull, "pull", "", "")
		fs.BoolVar(&o.Build, "build", false, "")
		fs.BoolVar(&o.NoBuild, "no-build", false, "")
		fs.BoolVar(&o.Wait, "wait", false, "")
		waitTimeout := fs.Int("wait-timeout", 0, "")
		fs.BoolVar(&o.Rollout, "rollout", false, "")
		rolloutTimeout := fs.Int("rollout-timeout", int(cmm.DefaultRolloutTimeout/time.Second), "")
		minReady := fs.Int("min-ready", 5, "")
		view := fs.Bool("view", false, "")
		netFlag := fs.Bool("net", false, "")
		services, err := parseInterspersed(fs, args)
		if err != nil {
			return err
		}
		if o.ForceRecreate && o.NoRecreate {
			return usageError{errors.New("--force-recreate and --no-recreate are incompatible")}
		}
		if o.Build && o.NoBuild {
			return usageError{errors.New("--build and --no-build are incompatible")}
		}
		if *view && *netFlag {
			return usageError{errors.New("--view and --net are incompatible (--net has its own tabs)")}
		}
		attachView := (*view || *netFlag) && !*detach && wantsAttach(nil) // -d --view: open it, stay here
		if *view || *netFlag {
			*detach = true // the view's tabs show the logs
		}
		if o.Wait {
			*detach = true // --wait implies -d, as in compose
			o.WaitTimeout = time.Duration(*waitTimeout) * time.Second
		}
		if o.Rollout {
			if *rolloutTimeout <= 0 || *minReady < 0 {
				return usageError{errors.New("--rollout-timeout must be positive and --min-ready not negative")}
			}
			o.RolloutTimeout = time.Duration(*rolloutTimeout) * time.Second
			o.MinReady = time.Duration(*minReady) * time.Second
			*detach = true // a rollout leaves the project running
		}
		if !cmm.ValidPull(o.Pull) {
			return usageError{fmt.Errorf("invalid --pull %q", o.Pull)}
		}
		g.load.Services = services
		r, err := cmmRunner(ctx, g, out)
		if err != nil {
			return err
		}
		if *netFlag { // apps for the services brought up (the selection and its dependencies)
			if err := r.Up(ctx, o); err != nil {
				return err
			}
			return cmmNetUp(out, g, r.Project, attachView)
		}
		if *view {
			if err := r.Up(ctx, o); err != nil {
				return err
			}
			g.load.Services = nil // every service gets a tab
			p, err := cmm.Load(ctx, g.load)
			if err != nil {
				return err
			}
			return cmmView(out, cmmSessions, g, p, attachView)
		}
		if *detach {
			return r.Up(ctx, o)
		}
		return upAttached(ctx, r, o, services, out)
	case "down":
		var o cmm.DownOptions
		fs.BoolVar(&o.Volumes, "v", false, "")
		fs.BoolVar(&o.Volumes, "volumes", false, "")
		fs.BoolVar(&o.RemoveOrphans, "remove-orphans", false, "")
		if err := parseNoArgs(fs, args); err != nil {
			return err
		}
		r, err := cmmRunner(ctx, g, out)
		if err != nil {
			return err
		}
		if err := r.Down(ctx, o); err != nil {
			return err
		}
		cmmCloseView(out, cmmSessions, g.machine, r.Project.Name)
		cmmNetDown(out, g.machine, r.Project.Name)
		return nil
	case "ps":
		var o cmm.PsOptions
		fs.BoolVar(&o.All, "a", false, "")
		fs.BoolVar(&o.All, "all", false, "")
		fs.BoolVar(&o.Quiet, "q", false, "")
		services, err := parseInterspersed(fs, args)
		if err != nil {
			return err
		}
		o.Services = services
		r, err := cmmRunner(ctx, g, out)
		if err != nil {
			return err
		}
		return r.Ps(ctx, out, o)
	}
	return cmmOps(ctx, g, cmd, args, out)
}

// parseNoArgs parses flags and refuses positional args (down web would
// otherwise take the whole project down).
func parseNoArgs(fs *flag.FlagSet, args []string) error {
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usageError{fmt.Errorf("%s takes no service names (got %s)", fs.Name(), strings.Join(pos, " "))}
	}
	return nil
}

func cmmConfig(ctx context.Context, g cmmGlobal, servicesOnly bool, out io.Writer) error {
	p, err := cmm.Load(ctx, g.load)
	if err != nil {
		return err
	}
	if servicesOnly {
		for _, s := range p.ServiceNames() {
			fmt.Fprintln(out, s)
		}
		return nil
	}
	b, err := p.MarshalYAML()
	if err != nil {
		return fmt.Errorf("render project: %w", err)
	}
	_, err = out.Write(b)
	return err
}

// cmmRunner loads the project and connects to the machine's Docker API.
func cmmRunner(ctx context.Context, g cmmGlobal, out io.Writer) (*cmm.Runner, error) {
	p, err := cmm.Load(ctx, g.load)
	if err != nil {
		return nil, err
	}
	c, err := cmmConnect(g.machine)
	if err != nil {
		return nil, err
	}
	r := &cmm.Runner{Engine: c, Project: p, Out: out, Builder: cmmBuilder(g.machine), Auth: regauth.PullAuthFunc()}
	if mover, err := cmm.NewEnginePorts(c.DaemonHost()); err == nil {
		r.Ports = mover
	}
	return r, nil
}
