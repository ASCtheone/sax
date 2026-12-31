package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"time"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	metricsclient "k8s.io/metrics/pkg/client/clientset/versioned"

	"github.com/asc/sax/kube/internal/dashboard"
)

const (
	// defaultDashboardListen is this machine only, on a free port.
	defaultDashboardListen = "127.0.0.1:0"
	dashboardShutdown      = 5 * time.Second
	dashboardHeaderTimeout = 10 * time.Second
)

func dashboardCmd(ctx context.Context, args []string, e Env) error {
	fs := flag.NewFlagSet("dashboard", flag.ContinueOnError)
	listen := fs.String("listen", defaultDashboardListen, "")
	kcFlag := fs.String("kubeconfig", "", "")
	kctx := fs.String("context", "", "")
	if err := parse(fs, args); err != nil {
		return err
	}
	conf, who, err := dashboardConfig(e, *kcFlag, *kctx)
	if err != nil {
		return err
	}
	clients, err := dashboardClients(conf)
	if err != nil {
		return err
	}
	token, err := dashboard.NewToken()
	if err != nil {
		return err
	}
	srv, err := dashboard.New(clients, dashboard.Options{Token: token})
	if err != nil {
		return err
	}
	ln, err := e.Listen(*listen)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", *listen, err)
	}
	if !loopback(ln.Addr()) {
		fmt.Fprintf(e.ErrOut, "warning: %s is reachable from other machines, over plain HTTP: whoever has the URL acts as %s\n", ln.Addr(), who)
	}
	url := "http://" + ln.Addr().String() + "/?" + dashboard.TokenParam + "=" + token
	fmt.Fprintf(e.Out, "%s\n\nOpen it in a browser. The dashboard acts as %s: whoever has this URL can\nscale, restart and delete with those rights. Ctrl-C stops it.\n", url, who)
	if e.Ready != nil {
		e.Ready(url)
	}
	return serveDashboard(ctx, srv, ln)
}

// serveDashboard serves until ctx ends; requests (the event streams
// too) end with it.
func serveDashboard(ctx context.Context, srv *dashboard.Server, ln net.Listener) error {
	hs := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: dashboardHeaderTimeout,
		BaseContext: func(net.Listener) context.Context { return ctx }}
	watchDone := make(chan struct{})
	go func() { srv.Run(ctx); close(watchDone) }()
	errc := make(chan error, 1)
	go func() { errc <- hs.Serve(ln) }()
	var err error
	select {
	case err = <-errc:
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.Background(), dashboardShutdown)
		defer cancel()
		err = hs.Shutdown(sctx)
	}
	<-watchDone
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// dashboardConfig is the client config: --kubeconfig, else what kubectl
// would use, else this machine's admin's or node's; and who it acts as.
func dashboardConfig(e Env, kc, kctx string) (*rest.Config, string, error) {
	rules := &clientcmd.ClientConfigLoadingRules{}
	if v := e.Getenv(clientcmd.RecommendedConfigPathEnvVar); v != "" {
		rules.Precedence = filepath.SplitList(v)
	} else if home := e.Getenv("HOME"); home != "" {
		rules.Precedence = []string{filepath.Join(home, clientcmd.RecommendedHomeDir, clientcmd.RecommendedFileName)}
	}
	switch {
	case kc != "":
		rules.ExplicitPath = kc
	case defaultKubeconfig(e) != "":
		rules.ExplicitPath = defaultKubeconfig(e)
	}
	cc := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{CurrentContext: kctx})
	conf, err := cc.ClientConfig()
	if err != nil {
		return nil, "", fmt.Errorf("no cluster to show (sax k init or join, or --kubeconfig): %w", err)
	}
	who := "the kubeconfig's user"
	if raw, err := cc.RawConfig(); err == nil {
		name := raw.CurrentContext
		if kctx != "" {
			name = kctx
		}
		if c, ok := raw.Contexts[name]; ok && c.AuthInfo != "" {
			who = fmt.Sprintf("the kubeconfig's user %q", c.AuthInfo)
		}
	}
	return conf, who, nil
}

func dashboardClients(conf *rest.Config) (dashboard.Clients, error) {
	kube, err := kubernetes.NewForConfig(conf)
	if err != nil {
		return dashboard.Clients{}, err
	}
	dyn, err := dynamic.NewForConfig(conf)
	if err != nil {
		return dashboard.Clients{}, err
	}
	m, err := metricsclient.NewForConfig(conf)
	if err != nil {
		return dashboard.Clients{}, err
	}
	return dashboard.Clients{Kube: kube, Dynamic: dyn, Metrics: m}, nil
}

func loopback(a net.Addr) bool {
	t, ok := a.(*net.TCPAddr)
	return ok && t.IP.IsLoopback()
}
