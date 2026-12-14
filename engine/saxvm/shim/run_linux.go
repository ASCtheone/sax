//go:build linux

package shim

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"

	bootapi "github.com/containerd/containerd/api/runtime/bootstrap/v1"
	taskAPI "github.com/containerd/containerd/api/runtime/task/v3"
	"github.com/containerd/containerd/v2/pkg/namespaces"
	"github.com/containerd/containerd/v2/pkg/protobuf"
	"github.com/containerd/containerd/v2/pkg/shim"
	"github.com/containerd/fifo"
	"github.com/containerd/log"
	"github.com/containerd/ttrpc"
	"golang.org/x/sys/unix"
	"google.golang.org/protobuf/proto"

	"github.com/asc/sax/engine/saxvm/vmm"
)

// Run is the shim binary. containerd starts it three ways: "start" (spawn
// the server and print its address), "delete" (clean up after a dead
// shim), and with no action (serve the task API on fd 3).
//
// It speaks both of containerd's shim start protocols: containerd 2.x sends
// bootstrap parameters on stdin and wants a bootstrap result, containerd
// 1.x sends runtime options and wants the address as text. containerd's own
// shim runner (pkg/shim) only does the first, and Ubuntu 24.04 and Debian
// ship containerd 1.x.
func Run() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "%s: %s", RuntimeName, err)
		os.Exit(1)
	}
}

type flags struct {
	namespace, id, address, bundle string
	debug, version                 bool
	action                         string
}

func parseFlags(args []string) (flags, error) {
	var f flags
	fs := flag.NewFlagSet(RuntimeName, flag.ContinueOnError)
	fs.StringVar(&f.namespace, "namespace", "", "namespace")
	fs.StringVar(&f.id, "id", "", "id of the task")
	fs.StringVar(&f.address, "address", "", "containerd's grpc address")
	fs.StringVar(&f.bundle, "bundle", "", "bundle path (delete)")
	fs.String("publish-binary", "", "containerd binary (containerd 1.x; unused: events go over ttrpc)")
	fs.String("socket", "", "unused")
	fs.BoolVar(&f.debug, "debug", false, "debug logging")
	fs.BoolVar(&f.version, "v", false, "print the version")
	if err := fs.Parse(args); err != nil {
		return f, err
	}
	f.action = fs.Arg(0)
	return f, nil
}

func run() error {
	f, err := parseFlags(os.Args[1:])
	if err != nil {
		return err
	}
	if f.version {
		fmt.Println(RuntimeName)
		return nil
	}
	if f.namespace == "" {
		return errors.New("shim namespace cannot be empty")
	}
	ctx := namespaces.WithNamespace(context.Background(), f.namespace)
	switch f.action {
	case "start":
		return start(ctx, f, os.Stdin, os.Stdout)
	case "delete":
		return deleteAction(ctx, f, os.Stdout)
	case "":
		return serve(ctx, f)
	default:
		return fmt.Errorf("unknown action %q", f.action)
	}
}

// bootstrap reads containerd's start input: bootstrap parameters from
// containerd 2.x (matching our id and namespace), else containerd 1.x.
func bootstrap(input []byte, f flags) (*bootapi.BootstrapParams, bool) {
	p := &bootapi.BootstrapParams{}
	if len(input) > 0 && proto.Unmarshal(input, p) == nil && p.InstanceID == f.id && p.Namespace == f.namespace {
		return p, true
	}
	return &bootapi.BootstrapParams{
		InstanceID: f.id, Namespace: f.namespace,
		ContainerdGrpcAddress: f.address, ContainerdTtrpcAddress: os.Getenv("TTRPC_ADDRESS"),
	}, false
}

func start(ctx context.Context, f flags, in io.Reader, out io.Writer) error {
	input, err := io.ReadAll(io.LimitReader(in, 10<<20))
	if err != nil {
		return fmt.Errorf("read stdin: %w", err)
	}
	params, modern := bootstrap(input, f)
	res, err := Manager{}.Start(ctx, params)
	if err != nil {
		return err
	}
	if !modern {
		_, err = io.WriteString(out, res.Address) // containerd 1.x: ttrpc, task v2
		return err
	}
	b, err := proto.Marshal(res)
	if err != nil {
		return err
	}
	_, err = out.Write(b)
	return err
}

func deleteAction(ctx context.Context, f flags, out io.Writer) error {
	ss, err := Manager{}.Stop(ctx, f.id)
	if err != nil {
		return err
	}
	b, err := proto.Marshal(&taskAPI.DeleteResponse{
		Pid: uint32(ss.Pid), ExitStatus: uint32(ss.ExitStatus), ExitedAt: protobuf.ToTimestamp(ss.ExitedAt),
	})
	if err != nil {
		return err
	}
	_, err = out.Write(b)
	return err
}

// serve runs the task service on the socket containerd's start made (fd 3)
// until the container is gone and containerd shuts the shim down.
func serve(ctx context.Context, f flags) error {
	setLogger(ctx, f.debug)
	signal.Ignore(unix.SIGPIPE)
	l, err := net.FileListener(os.NewFile(3, "socket"))
	if err != nil {
		return fmt.Errorf("shim socket: %w", err)
	}
	pub, err := shim.NewPublisher(os.Getenv("TTRPC_ADDRESS"))
	if err != nil {
		return fmt.Errorf("events: %w", err)
	}
	defer pub.Close()
	self, _ := os.Executable()
	cfg, cfgErr := vmm.LoadConfig(vmm.ConfigPath, filepath.Dir(self))
	done := make(chan struct{})
	var closed bool
	svc := New(ctx, pub, NewCreator(cfg, cfgErr), func() {
		if !closed {
			closed = true
			close(done)
		}
	})
	srv, err := ttrpc.NewServer()
	if err != nil {
		return err
	}
	registerTask(srv, svc)
	go func() { _ = srv.Serve(ctx, l) }()
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, unix.SIGTERM, unix.SIGINT)
	select {
	case <-done:
	case <-sigs:
	}
	return srv.Shutdown(context.WithoutCancel(ctx))
}

// setLogger writes the shim's log to the "log" fifo containerd made in the
// bundle, as every shim does.
func setLogger(ctx context.Context, debug bool) {
	if debug {
		_ = log.SetLevel("debug")
	}
	if w, err := fifo.OpenFifoDup2(ctx, "log", unix.O_WRONLY, 0o700, int(os.Stderr.Fd())); err == nil {
		log.L.Logger.SetOutput(w)
	}
}
