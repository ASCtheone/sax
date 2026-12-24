//go:build !sax_core && !sax_term && !sax_vm

package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/asc/sax/internal/cmmonitor"
)

const cmMonitorUsage = `usage: sax cm monitor [flags]        watch the engine: alert webhooks, serve /health and /metrics
       sax cm monitor test [flags]   send a test alert to the webhooks (exit 1 if one fails)

Alerts: a container that exits non-zero (not after docker stop/kill/rm -f),
runs out of memory, turns unhealthy (and healthy again) or restarts in a
loop; the engine not answering (and back); low disk under the engine root.
One alert per container and kind per --cooldown; the rest are counted and
summarised. GET /health answers 503 when the engine is down, a watched
container is unhealthy or the disk is low.

flags (each also from the environment variable in brackets, e.g. in
/etc/sax/monitor.env for the sax-monitor service):
`

// doCMMonitor runs sax cm monitor with args (after "monitor").
func doCMMonitor(args []string, stdout, stderr io.Writer) int {
	test := len(args) > 0 && args[0] == "test"
	if test {
		args = args[1:]
	}
	if len(args) > 0 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(stdout, helpText("cm", cmMonitorUsage+cmmonitor.FlagHelp()))
		return 0
	}
	cfg, err := cmmonitor.ParseConfig(args, os.LookupEnv)
	if err != nil {
		fmt.Fprintf(stderr, "%s\n%s\n", says("cm", "sax cm monitor: "+err.Error()), helpText("cm", cmMonitorUsage+cmmonitor.FlagHelp()))
		return 2
	}
	host, _ := os.Hostname()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if test {
		return cmMonitorTest(ctx, cfg, host, stdout, stderr)
	}
	return cmMonitorRun(ctx, cfg, host, stderr)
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
