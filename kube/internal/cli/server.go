package cli

import (
	"context"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/asc/sax/kube/internal/apiserver"
	"github.com/asc/sax/kube/internal/pki"
	"github.com/asc/sax/kube/internal/store"
)

// storeFile is the store, in the data directory.
const storeFile = "store.db"

func server(ctx context.Context, args []string, e Env) error {
	fs := flag.NewFlagSet("server", flag.ContinueOnError)
	listen := fs.String("listen", defaultListen, "")
	dir := fs.String("data-dir", e.DataDir, "")
	hostList := fs.String("host", "", "")
	if err := parse(fs, args); err != nil {
		return err
	}
	host, port, err := net.SplitHostPort(*listen)
	if err != nil {
		return usageError{fmt.Errorf("--listen %q: %w", *listen, err)}
	}
	if err := os.MkdirAll(*dir, 0o700); err != nil {
		return err
	}
	st, err := store.Open(filepath.Join(*dir, storeFile))
	if err != nil {
		return err
	}
	defer st.Close()
	srv := apiserver.New(st, e.Build)
	if err := srv.Init(); err != nil {
		return err
	}
	hosts := hostsFor(host, *hostList)
	certs := pki.New(filepath.Join(*dir, "pki"))
	if err := certs.Ensure(hosts); err != nil {
		return err
	}
	tlsConf, err := certs.ServerTLS()
	if err != nil {
		return err
	}
	url := "https://" + net.JoinHostPort(hosts[0], port)
	kc, err := certs.Kubeconfig(url)
	if err != nil {
		return err
	}
	if err := pki.WriteFile(filepath.Join(*dir, kubeconfigFile), kc, 0o600); err != nil {
		return err
	}
	l, err := e.Listen(*listen)
	if err != nil {
		return err
	}
	go srv.Compact(ctx, compactEvery, func(f string, a ...any) { fmt.Fprintf(e.ErrOut, "sax k server: "+f+"\n", a...) })
	fmt.Fprintf(e.ErrOut, "sax k server %s: serving on https://%s, kubeconfig in %s (sax k kubeconfig)\n",
		e.Build.Version, l.Addr(), filepath.Join(*dir, kubeconfigFile))
	if e.Ready != nil {
		e.Ready("https://" + l.Addr().String())
	}
	return apiserver.Serve(ctx, l, &http.Server{Handler: apiserver.Authenticated(srv.Handler()), TLSConfig: tlsConf})
}

// hostsFor is the names the server certificate is for, the one the
// kubeconfig uses first: the listen address unless it is a wildcard,
// then --host's.
func hostsFor(listenHost, extra string) []string {
	var hosts []string
	if ip := net.ParseIP(listenHost); listenHost != "" && (ip == nil || !ip.IsUnspecified()) {
		hosts = append(hosts, listenHost)
	}
	for _, h := range strings.Split(extra, ",") {
		if h = strings.TrimSpace(h); h != "" {
			hosts = append(hosts, h)
		}
	}
	if len(hosts) == 0 {
		hosts = append(hosts, "127.0.0.1")
	}
	return hosts
}
