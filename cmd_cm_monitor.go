//go:build !sax_core && !sax_term && !sax_vm

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/asc/sax/internal/cmmonitor"
	"github.com/asc/sax/internal/kctl"
)

const cmMonitorUsage = `usage: sax cm monitor [flags]        watch the engine: alert webhooks, serve /health and /metrics
       sax cm monitor test [flags]   send a test alert to the webhooks (exit 1 if one fails)
       sax cm monitor unit-failed [flags] UNIT
                                     alert that a systemd unit failed (what sax-alert@.service runs)

Alerts: a container that exits non-zero (not after docker stop/kill/rm -f),
runs out of memory, turns unhealthy (and healthy again) or restarts in a
loop; the engine not answering (and back); low disk under the engine root.
With a sax k cluster (--kubeconfig FILE, or auto for sax k's admin
kubeconfig; off by default): a node NotReady (and Ready again), a pod in CrashLoopBackOff,
killed for memory or Pending past --k-pending-after, and a failed Job.
One alert per container and kind per --cooldown; the rest are counted and
summarised. GET /health answers 503 when the engine is down, a watched
container is unhealthy or the disk is low.

flags (each also from the environment variable in brackets, e.g. in
/etc/sax/monitor.env for the sax-monitor service):
`

// doCMMonitor runs sax cm monitor with args (after "monitor").
func doCMMonitor(args []string, stdout, stderr io.Writer) int {
	sub := ""
	if len(args) > 0 && (args[0] == "test" || args[0] == "unit-failed") {
		sub, args = args[0], args[1:]
	}
	if len(args) > 0 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(stdout, helpText("cm", cmMonitorUsage+cmmonitor.FlagHelp()))
		return 0
	}
	var unit string
	if sub == "unit-failed" {
		var ok bool
		if args, unit, ok = splitUnitArg(args); !ok {
			return cmMonitorUsageError(stderr, "unit-failed takes one unit name")
		}
	}
	cfg, err := cmmonitor.ParseConfig(args, os.LookupEnv)
	if err != nil {
		return cmMonitorUsageError(stderr, err.Error())
	}
	host, _ := os.Hostname()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch sub {
	case "test":
		return cmMonitorTest(ctx, cfg, host, stdout, stderr)
	case "unit-failed":
		return cmMonitorUnitFailed(ctx, cfg, host, unit, stderr)
	}
	return cmMonitorRun(ctx, cfg, host, stderr)
}

// cmMonitorUsageError reports a usage error; the exit code is 2.
func cmMonitorUsageError(stderr io.Writer, msg string) int {
	fmt.Fprintf(stderr, "%s\n%s\n", says("cm", "sax cm monitor: "+msg), helpText("cm", cmMonitorUsage+cmmonitor.FlagHelp()))
	return 2
}

// splitUnitArg takes the one argument that is not a flag (the unit) out
// of args; ok is false unless there is exactly one. Every monitor flag
// takes a value, given as --flag value or --flag=value.
func splitUnitArg(args []string) (flags []string, unit string, ok bool) {
	var units []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case !strings.HasPrefix(a, "-"):
			units = append(units, a)
		case strings.Contains(a, "="):
			flags = append(flags, a)
		default:
			flags = append(flags, a)
			if i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
		}
	}
	if len(units) != 1 {
		return nil, "", false
	}
	return flags, units[0], true
}

// cmMonitorUnitFailed alerts the webhooks that unit failed. With no
// webhook it says so and succeeds: OnFailure has nobody else to tell.
func cmMonitorUnitFailed(ctx context.Context, cfg cmmonitor.Config, host, unit string, stderr io.Writer) int {
	_, err := cmmonitor.SendUnitFailed(ctx, cfg.Webhooks, cmmonitor.DefaultDelivery, host, unit, time.Now())
	if errors.Is(err, cmmonitor.ErrNoWebhooks) {
		fmt.Fprintln(stderr, says("cm", "sax cm monitor: "+unit+" failed; no webhook configured to alert"))
		return 0
	}
	if err != nil {
		fmt.Fprintln(stderr, says("cm", "sax cm monitor unit-failed: "+err.Error()))
		return 1
	}
	return 0
}

// cmMonitorTest sends a test alert to every webhook and reports each.
func cmMonitorTest(ctx context.Context, cfg cmmonitor.Config, host string, stdout, stderr io.Writer) int {
	res, err := cmmonitor.SendTest(ctx, cfg.Webhooks, cmmonitor.DefaultDelivery, host, time.Now())
	for _, r := range res {
		if r.Err != nil {
			fmt.Fprintf(stdout, "FAIL  %v\n", r.Err)
			continue
		}
		fmt.Fprintf(stdout, "ok    %s\n", r.Webhook)
	}
	if err != nil {
		if len(res) == 0 {
			fmt.Fprintln(stderr, says("cm", "sax cm monitor test: "+err.Error()))
		}
		return 1
	}
	return 0
}

// monitorCluster is the sax k cluster --kubeconfig names, nil for none.
func monitorCluster(cfg cmmonitor.Config, logger *log.Logger) cmmonitor.Cluster {
	home, _ := os.UserHomeDir()
	kc := cmmonitor.ResolveKubeconfig(cfg.Kubeconfig, home, func(p string) bool {
		_, err := os.Stat(p)
		return err == nil
	})
	if kc == "" {
		return nil
	}
	logger.Printf("watching the sax k cluster of %s (nodes, pods, jobs)", kc)
	return kctl.New(kctl.Target{Kubeconfig: kc})
}

// cmMonitorRun watches the engine until a signal.
func cmMonitorRun(ctx context.Context, cfg cmmonitor.Config, host string, stderr io.Writer) int {
	logger := log.New(stderr, "sax cm monitor: ", 0)
	if len(cfg.Webhooks) == 0 {
		logger.Print("no webhook configured (--webhook or SAX_MONITOR_WEBHOOK): alerts are only logged")
	}
	for _, w := range cfg.Webhooks {
		logger.Printf("alerts go to %s", w)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	n := cmmonitor.NewNotifier(cfg.Webhooks, cmmonitor.DefaultDelivery, logger.Printf)
	n.Start(ctx)
	m := cmmonitor.New(cfg, cmmonitor.Deps{
		Engine: cmmonitor.NewSocketEngine(cfg.Engine, cfg.Project), Sink: n, Logf: logger.Printf, Host: host,
		Cluster: monitorCluster(cfg, logger),
	})
	scope := "all containers"
	if cfg.Project != "" {
		scope = "project " + cfg.Project
	}
	logger.Printf("watching %s (%s; disk %s)", cfg.Engine, scope, cfg.Root)
	err := m.Run(ctx)
	cancel() // Run fails at once if it can't listen: stop the workers too
	n.Wait()
	if err != nil {
		logger.Print(err)
		return 1
	}
	return 0
}
