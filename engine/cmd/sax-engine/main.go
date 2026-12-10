// sax-engine is the sax container engine: a Docker Engine API server on top
// of containerd. It runs inside the sax container machine (and, later,
// natively on Linux).
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/containerd"
	"github.com/asc/sax/engine/containers"
	"github.com/asc/sax/engine/host"
)

// Set with -ldflags "-X main.version=... -X main.commit=...".
var (
	version = "dev"
	commit  = ""
)

type options struct {
	listen, containerd, namespace, root string
}

func main() {
	var o options
	flag.StringVar(&o.listen, "listen", "/run/sax/engine.sock", "unix socket for the Docker API")
	flag.StringVar(&o.containerd, "containerd", "/run/containerd/containerd.sock", "containerd socket")
	flag.StringVar(&o.namespace, "namespace", "sax", "containerd namespace")
	flag.StringVar(&o.root, "root", "/var/lib/sax/engine", "engine state directory")
	flag.Parse()
	if err := run(o); err != nil {
		log.Fatalf("sax-engine: %v", err)
	}
}

func run(o options) error {
	if err := os.MkdirAll(o.root, 0o711); err != nil {
		return fmt.Errorf("create root: %w", err)
	}
	id, err := engineID(o.root)
	if err != nil {
		return err
	}
	b, err := containerd.New(o.containerd, o.namespace)
	if err != nil {
		return err
	}
	defer b.Close()
	store, err := containers.OpenStore(filepath.Join(o.root, "containers"))
	if err != nil {
		return err
	}
	mgr := containers.NewManager(context.Background(), store, b.Runtime())
	ln, err := listenUnix(o.listen)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           api.New(api.Config{Version: version, GitCommit: commit, ID: id, RootDir: o.root}, engine{b, mgr}, host.Real{}),
		ReadHeaderTimeout: 10 * time.Second,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	log.Printf("sax-engine %s: Docker API on unix://%s (containerd %s, namespace %s)", version, o.listen, o.containerd, o.namespace)

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	select {
	case err := <-errc:
		return fmt.Errorf("serve: %w", err)
	case s := <-sig:
		log.Printf("sax-engine: %s, shutting down", s)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return srv.Shutdown(ctx)
}

// listenUnix replaces a stale socket and restricts it to its owner group.
func listenUnix(path string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create socket dir: %w", err)
	}
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&fs.ModeSocket == 0 {
			return nil, fmt.Errorf("%s exists and is not a socket", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, fmt.Errorf("remove stale socket: %w", err)
		}
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen %s: %w", path, err)
	}
	if err := os.Chmod(path, 0o660); err != nil {
		ln.Close()
		return nil, fmt.Errorf("chmod socket: %w", err)
	}
	return ln, nil
}

// engine joins the containerd backend (system, images) and the container
// manager into the API's Backend.
type engine struct {
	*containerd.Backend
	*containers.Manager
}

// engineID is a stable random ID kept in <root>/engine-id.
func engineID(root string) (string, error) {
	p := filepath.Join(root, "engine-id")
	b, err := os.ReadFile(p)
	if err == nil && len(strings.TrimSpace(string(b))) > 0 {
		return strings.TrimSpace(string(b)), nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("read engine id: %w", err)
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate engine id: %w", err)
	}
	id := hex.EncodeToString(raw)
	if err := os.WriteFile(p, []byte(id+"\n"), 0o644); err != nil {
		return "", fmt.Errorf("write engine id: %w", err)
	}
	return id, nil
}
