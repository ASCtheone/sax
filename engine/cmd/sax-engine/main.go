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
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/asc/sax/engine/api"
	"github.com/asc/sax/engine/buildkit"
	"github.com/asc/sax/engine/containerd"
	"github.com/asc/sax/engine/containers"
	"github.com/asc/sax/engine/events"
	"github.com/asc/sax/engine/fdstore"
	"github.com/asc/sax/engine/host"
	"github.com/asc/sax/engine/networks"
	"github.com/asc/sax/engine/ports"
	"github.com/asc/sax/engine/volumes"
)

// Set with -ldflags "-X main.version=... -X main.commit=...".
var (
	version = "dev"
	commit  = ""
)

type options struct {
	listen, containerd, namespace, root string
	cniBin, bridge, runDir, egressPort  string
	buildkit                            string // buildkitd address; "" for no builder
	egressUpstreamCA                    string // extra roots for credential hosts (PEM file)
	group                               string // the socket's group; "" keeps root's
	hostPaths                           string // "wsl": clients send Windows paths
	addRuntimes                         runtimeFlags
	vmRuntime                           string // --isolation vm's runtime; "": kata when installed
}

// runtimeFlags is --add-runtime NAME=SHIM, repeatable.
type runtimeFlags []string

func (r *runtimeFlags) String() string     { return strings.Join(*r, ",") }
func (r *runtimeFlags) Set(v string) error { *r = append(*r, v); return nil }

// kataShim is Kata Containers' containerd shim: each container in its own
// VM. Found on PATH, it is the kata runtime and --isolation vm's.
const kataShim = "containerd-shim-kata-v2"

// saxvmShim is sax's own VM runtime (engine/saxvm): each container in its
// own Cloud Hypervisor VM, booting in well under a second.
const saxvmShim = "containerd-shim-saxvm-v1"

// runtimes builds the engine's runtime table from the flags.
func runtimes(o options, lookPath func(string) (string, error)) (containers.Runtimes, error) {
	rt := containers.DefaultRuntimes()
	if _, err := lookPath(saxvmShim); err == nil {
		if err := rt.Add("saxvm", "io.containerd.saxvm.v1"); err != nil {
			return rt, err
		}
	}
	if _, err := lookPath(kataShim); err == nil {
		if err := rt.Add("kata", "io.containerd.kata.v2"); err != nil {
			return rt, err
		}
	}
	for _, a := range o.addRuntimes {
		name, shim, ok := strings.Cut(a, "=")
		if !ok {
			return rt, fmt.Errorf("--add-runtime %q: want NAME=SHIM (io.containerd.kata.v2)", a)
		}
		if err := rt.Add(name, shim); err != nil {
			return rt, fmt.Errorf("--add-runtime: %w", err)
		}
	}
	vm := o.vmRuntime
	if vm == "" {
		// sax's own first: it boots far faster than Kata
		for _, name := range []string{"saxvm", "kata"} {
			if rt.IsVM(name) {
				vm = name
				break
			}
		}
		if vm == "" {
			return rt, nil
		}
	}
	if err := rt.SetVM(vm); err != nil {
		return rt, fmt.Errorf("--vm-runtime: %w", err)
	}
	return rt, nil
}

func main() {
	var o options
	flag.StringVar(&o.listen, "listen", "/run/sax/engine.sock", "unix socket for the Docker API")
	flag.StringVar(&o.containerd, "containerd", "/run/containerd/containerd.sock", "containerd socket")
	flag.StringVar(&o.namespace, "namespace", "sax", "containerd namespace")
	flag.StringVar(&o.root, "root", "/var/lib/sax/engine", "engine state directory")
	flag.StringVar(&o.runDir, "run", "/run/sax", "runtime state directory (network namespaces, IP leases): tmpfs")
	flag.StringVar(&o.cniBin, "cni-bin", "/opt/cni/bin", "CNI plugin directory")
	flag.StringVar(&o.bridge, "bridge", "sax0", "interface name of the default bridge network")
	flag.StringVar(&o.egressPort, "egress-port", "3128", "port of sandbox networks' egress proxy on their gateway")
	flag.StringVar(&o.egressUpstreamCA, "egress-upstream-ca", "", "PEM file of CAs to trust, besides the system's, for the hosts sandbox credentials go to")
	flag.StringVar(&o.group, "group", "", "group that may use the socket, as dockerd's docker group (sax); empty: the owner's")
	flag.StringVar(&o.buildkit, "buildkit", "", "buildkitd address (unix:///run/buildkit/buildkitd.sock) behind docker build; empty: none")
	flag.StringVar(&o.hostPaths, "host-paths", "", "how clients name bind mount sources: \"\" (paths here) or wsl (Windows paths, C:\\x is /mnt/c/x)")
	flag.Var(&o.addRuntimes, "add-runtime", "an OCI runtime for --runtime, NAME=SHIM (kata=io.containerd.kata.v2); repeatable")
	flag.StringVar(&o.vmRuntime, "vm-runtime", "", "the runtime --isolation vm uses; empty: kata when "+kataShim+" is installed")
	flag.Parse()
	if !containers.ValidHostPaths(o.hostPaths) {
		log.Fatalf("sax-engine: --host-paths %q: want \"\" or wsl", o.hostPaths)
	}
	containers.SetHostPaths(o.hostPaths)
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
	if err := containerd.SweepViews(); err != nil {
		log.Printf("sweep leftover container views: %v", err)
	}
	store, err := containers.OpenStore(filepath.Join(o.root, "containers"))
	if err != nil {
		return err
	}
	resolv := hostResolvConf("/etc/resolv.conf", "/run/systemd/resolve/resolv.conf")
	upstream, err := upstreamRoots(o.egressUpstreamCA)
	if err != nil {
		return err
	}
	nets, err := networks.New(networks.Options{UpstreamRoots: upstream,
		Dir: filepath.Join(o.root, "networks"), NetNSDir: filepath.Join(o.runDir, "netns"), CNIDir: filepath.Join(o.runDir, "cni"),
		BinDir: o.cniBin, HostResolvConf: resolv, DefaultBridge: o.bridge, EgressPort: o.egressPort, Logf: log.Printf,
	})
	if err != nil {
		return err
	}
	defer nets.Close()
	bus := events.New()
	vols, err := volumes.Open(filepath.Join(o.root, "volumes"))
	if err != nil {
		return err
	}
	fds := fdstore.Open()
	proxy, err := portProxy(fds)
	if err != nil {
		return err
	}
	rts, err := runtimes(o, exec.LookPath)
	if err != nil {
		return err
	}
	if rts.VM() != "" {
		log.Printf("isolation vm: runtime %s", rts.VM())
	}
	mgr := containers.NewManager(context.Background(), containers.Deps{Store: store, Runtime: b.Runtime(), Networks: nets, Ports: proxy, Volumes: vols, Events: bus, Cgroups: cgroupsOf(), Runtimes: &rts})
	if left := fds.Release(); len(left) > 0 { // ports of containers that did not come back
		log.Printf("ports: closed %d kept sockets nobody publishes: %v", len(left), left)
	}
	ln, err := listenUnix(o.listen, o.group)
	if err != nil {
		return err
	}
	images := newImageBackend(b, bus)
	cfg := api.Config{Version: version, GitCommit: commit, ID: id, RootDir: o.root, Runtimes: rts.List()}
	if o.buildkit != "" {
		bk, err := buildkit.New(o.buildkit)
		if err != nil {
			return err
		}
		defer bk.Close()
		bk.OnBuilt = images.publishBuilt
		cfg.BuildKit = bk // only when set: a nil *Proxy would not be a nil interface
	}
	srv := newHTTPServer(api.New(cfg, engine{images, mgr}, host.Real{}))
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	log.Printf("sax-engine %s: Docker API on unix://%s (containerd %s, namespace %s, buildkit %q)", version, o.listen, o.containerd, o.namespace, o.buildkit)
	// the socket accepts now: units ordered after the engine may start
	if err := fds.Ready(); err != nil {
		log.Printf("sax-engine: %v", err)
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	select {
	case err := <-errc:
		return fmt.Errorf("serve: %w", err)
	case s := <-sig:
		log.Printf("sax-engine: %s, shutting down", s)
	}
	if err := fds.Stopping(); err != nil {
		log.Printf("sax-engine: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return srv.Shutdown(ctx)
}

// closer ends long-lived streams (api.Server.Close).
type closer interface {
	http.Handler
	Close()
}

// newHTTPServer serves h. Shutdown first ends h's long-lived streams
// (the machine's port watch, logs -f, wait), so it finishes promptly;
// other requests, such as a start or a pull, still run to completion.
func newHTTPServer(h closer) *http.Server {
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	srv.RegisterOnShutdown(h.Close)
	return srv
}

// listenUnix replaces a stale socket and restricts it to its owner and
// group: the given one (members may use the engine), else the owner's. A
// group that doesn't exist is logged and skipped, as dockerd does.
func listenUnix(path, group string) (net.Listener, error) {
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
	if group == "" {
		return ln, nil
	}
	g, err := user.LookupGroup(group)
	if err != nil {
		log.Printf("socket group %q: %v; only the owner can use %s", group, err, path)
		return ln, nil
	}
	gid, err := strconv.Atoi(g.Gid)
	if err == nil {
		err = os.Chown(path, -1, gid)
	}
	if err != nil {
		ln.Close()
		return nil, fmt.Errorf("socket group %s: %w", group, err)
	}
	return ln, nil
}

// engine joins the containerd backend (system, images) and the container
// manager into the API's Backend.
// engine sets sandbox credentials through its containers manager.
var (
	_ api.CredentialBackend = engine{}
	_ api.EgressBackend     = engine{}
)

type engine struct {
	imageBackend
	*containers.Manager
}

// hostResolvConf is the host's resolv.conf, or systemd-resolved's real
// one when the first lists only a loopback stub (containers cannot reach
// it), as Docker does.
func hostResolvConf(primary, resolved string) []byte {
	b, _ := os.ReadFile(primary)
	if len(networks.Upstreams(b)) > 0 {
		return b
	}
	if alt, err := os.ReadFile(resolved); err == nil && len(networks.Upstreams(alt)) > 0 {
		return alt
	}
	return b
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

// cgroupsOf is what the machine's cgroup tree offers, for resource limits.
func cgroupsOf() *containers.Cgroups {
	cg := containers.ProbeCgroups("/sys/fs/cgroup", "/proc/self/cgroup")
	log.Printf("cgroups: memory=%t cpu=%t cpuset=%s pids=%t io=%t io.weight=%t", cg.Memory, cg.CPU, cg.Cpus, cg.Pids, cg.IO, cg.IOWeight)
	return &cg
}

// portProxy listens for published ports. Under systemd (fds enabled) it
// keeps the listeners in the unit's descriptor store, so they stay open
// across engine restarts. Under rootlesskit (ROOTLESSKIT_STATE_DIR set),
// the listeners are in rootlesskit's network namespace, so its port
// driver also exposes each one on the host.
func portProxy(fds *fdstore.Store) (*ports.Proxy, error) {
	dir := os.Getenv("ROOTLESSKIT_STATE_DIR")
	if dir == "" {
		if fds.Enabled() {
			log.Printf("ports: kept in systemd's descriptor store across restarts")
			return ports.NewWithKeeper(net.Listen, fds), nil
		}
		return ports.New(), nil
	}
	rk, err := ports.NewRootlesskit(filepath.Join(dir, "api.sock"))
	if err != nil {
		return nil, err
	}
	expose, err := rk.Exposes()
	if err != nil {
		return nil, err
	}
	if !expose {
		log.Printf("rootless: rootlesskit's network driver forwards published ports (%s)", dir)
		return ports.New(), nil
	}
	log.Printf("rootless: publishing ports through rootlesskit (%s)", dir)
	return ports.NewWithExposer(net.Listen, rk), nil
}
