//go:build darwin

// sax-machine boots a Linux microVM with Virtualization.framework
// (Code-Hex/vz), shares host directories over virtio-fs, waits for sax-init
// to say hello over vsock, then runs commands in the guest. It is the only
// sax binary that needs the com.apple.security.virtualization entitlement.
//
//	sax-machine -ws $PWD -shell                  share $PWD at the same path, interactive PTY
//	sax-machine -ws ./test:/test -shell          share ./test at /test
//	sax-machine -ws $PWD -p 8080:80 -shell       host 127.0.0.1:8080 -> guest port 80
//	sax-machine -docker -- docker run --rm --network host alpine echo hi   private Docker engine
//	sax-machine -cm -state DIR -daemon           container machine (what `sax cm machine start` runs)
//	sax-machine attach -state DIR [-- cmd...]    shell or command in a running daemon's VM
//	sax-machine -ws $PWD -bench 5                boot+exec timing
package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Code-Hex/vz/v4"

	"github.com/asc/sax/machine/proto"
)

type options struct {
	kernel, initrd, console string
	image, data             string
	dataGiB                 int64
	logPath                 string
	mounts                  mountList
	ports                   portList
	socks                   sockList
	cpus                    uint
	memMiB                  uint64
	shell, net, docker, cm  bool
	rosetta                 bool // share Rosetta for x86-64 binaries when installed
	nested                  bool // KVM in the machine, when the Mac has it
	bench                   int
	state                   string // daemon run directory (status, sockets, logs)
	daemon                  bool
	argv                    []string
}

const logPrefix = "sax-machine:"

func parseFlags() options {
	exe, _ := os.Executable()
	outDir := filepath.Dir(exe)
	var o options
	flag.StringVar(&o.kernel, "kernel", filepath.Join(outDir, "vmlinux"), "uncompressed arm64 kernel Image")
	flag.StringVar(&o.initrd, "initrd", filepath.Join(outDir, "initrd.gz"), "initramfs")
	flag.StringVar(&o.image, "image", "", "read-only root filesystem image (erofs, from build-image.sh); -cm uses out/image/rootfs.erofs when present, \"none\" to skip it")
	flag.StringVar(&o.data, "data", "", "persistent data disk (raw, sparse; created and formatted ext4 on first use); -cm defaults to out/data.img with an image")
	flag.Int64Var(&o.dataGiB, "data-size", defaultDataGiB, "size in GiB of a new data disk")
	flag.Var(&o.mounts, "ws", "share HOST[:GUEST][:ro] over virtio-fs (repeatable; GUEST defaults to the same path)")
	flag.Var(&o.ports, "p", "map a port [HOSTIP:]HOSTPORT[:GUESTPORT] (repeatable; binds 127.0.0.1 unless HOSTIP is given)")
	flag.Var(&o.socks, "sock", "forward a host unix socket HOSTPATH:GUESTPATH to a guest socket under /run (repeatable)")
	flag.StringVar(&o.console, "console", filepath.Join(outDir, "console.log"), "guest serial console log")
	flag.StringVar(&o.logPath, "log", filepath.Join(outDir, "machine.log"), "host log (port-forward errors)")
	flag.UintVar(&o.cpus, "cpus", 2, "vCPUs")
	flag.Uint64Var(&o.memMiB, "mem", 512, "memory MiB")
	flag.BoolVar(&o.shell, "shell", false, "interactive shell (/bin/ss) in a PTY")
	flag.BoolVar(&o.net, "net", false, "add a NAT network card (guest gets an address over DHCP)")
	flag.BoolVar(&o.docker, "docker", false, "start a private dockerd in the guest (implies -net; binaries from out/docker)")
	flag.BoolVar(&o.cm, "cm", false, "start containerd + buildkitd in the guest (implies -net; binaries from out/cm; sockets in out/)")
	flag.BoolVar(&o.rosetta, "rosetta", true, "with -cm or -docker, share Apple's Rosetta for x86-64 Linux binaries when it is installed (else QEMU)")
	flag.BoolVar(&o.nested, "nested", true, "with -cm or -docker, nested virtualization (KVM in the guest, for saxvm) when the Mac supports it (M3 or later, macOS 15 or later)")
	flag.IntVar(&o.bench, "bench", 0, "boot the VM N times and report timings")
	flag.StringVar(&o.state, "state", "", "run directory: status file, agent and daemon sockets, logs, default data disk")
	flag.BoolVar(&o.daemon, "daemon", false, "keep the VM running until SIGTERM (needs -state); no command is run")
	flag.Parse()
	o.argv = flag.Args()
	runDir := outDir
	if o.state != "" {
		runDir = o.state
		applyStateDefaults(&o)
	}
	if o.docker {
		applyDockerDefaults(&o, outDir)
	}
	if o.cm {
		applyCMDefaults(&o, outDir, runDir)
	}
	return o
}

// applyStateDefaults keeps logs in the run directory unless given.
func applyStateDefaults(o *options) {
	set := map[string]bool{}
	flag.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if !set["console"] {
		o.console = filepath.Join(o.state, "console.log")
	}
	if !set["log"] {
		o.logPath = filepath.Join(o.state, "machine.log")
	}
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "attach" {
		os.Exit(attachMain(os.Args[2:]))
	}
	o := parseFlags()
	if o.daemon && o.state == "" {
		fmt.Fprintln(os.Stderr, logPrefix, "-daemon needs -state DIR")
		os.Exit(2)
	}
	if o.bench > 0 {
		os.Exit(runBench(o))
	}
	os.Exit(runOnce(o))
}

func runOnce(o options) int {
	m, err := boot(o)
	if err != nil {
		fmt.Fprintln(os.Stderr, logPrefix, err)
		return 1
	}
	defer m.shutdown()
	fmt.Fprintf(os.Stderr, logPrefix+" booted in %v (guest init ready)\n", m.bootTime.Round(time.Millisecond))

	if len(o.ports) > 0 {
		fwd, err := startPorts(o, m)
		if err != nil {
			fmt.Fprintln(os.Stderr, logPrefix, err)
			return 1
		}
		defer fwd.close()
		for _, p := range o.ports {
			fmt.Fprintf(os.Stderr, logPrefix+" port %s\n", p)
		}
	}

	if len(o.socks) > 0 {
		fwd, err := startSockForwards(o, m)
		if err != nil {
			fmt.Fprintln(os.Stderr, logPrefix, err)
			return 1
		}
		defer fwd.close()
		for _, s := range o.socks {
			fmt.Fprintf(os.Stderr, logPrefix+" socket %s\n", s)
		}
	}

	if o.cm {
		logger, err := hostLogger(o)
		if err != nil {
			fmt.Fprintln(os.Stderr, logPrefix, err)
			return 1
		}
		mirror := newPortMirror(m, logger)
		mirror.start()
		defer mirror.stop()
	}

	if o.daemon {
		return runDaemon(o, m)
	}
	argv := o.argv
	if o.shell || len(argv) == 0 {
		return m.interactive(defaultShell(o), o.mounts.workdir())
	}
	start := time.Now()
	code, err := m.run(argv, o.mounts.workdir(), os.Stdin, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, logPrefix, err)
		return 1
	}
	fmt.Fprintf(os.Stderr, logPrefix+" exec round-trip %v, exit %d\n", time.Since(start).Round(time.Millisecond), code)
	return code
}

func runBench(o options) int {
	argv := o.argv
	if len(argv) == 0 {
		argv = []string{"/bin/ss", "-c", "true"}
	}
	var boots, execs []time.Duration
	for i := 0; i < o.bench; i++ {
		t0 := time.Now()
		m, err := boot(o)
		if err != nil {
			fmt.Fprintln(os.Stderr, logPrefix, err)
			return 1
		}
		t1 := time.Now()
		_, err = m.run(argv, o.mounts.workdir(), strings.NewReader(""), discard{})
		t2 := time.Now()
		m.shutdown()
		if err != nil {
			fmt.Fprintln(os.Stderr, logPrefix, err)
			return 1
		}
		boots = append(boots, t1.Sub(t0))
		execs = append(execs, t2.Sub(t1))
		fmt.Printf("run %d: boot %v  exec %v  stop %v\n", i+1, t1.Sub(t0).Round(time.Millisecond),
			t2.Sub(t1).Round(time.Millisecond), time.Since(t2).Round(time.Millisecond))
	}
	fmt.Printf("median boot %v, median exec %v\n", median(boots), median(execs))
	return 0
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

// machine is one running VM.
type machine struct {
	vm       *vz.VirtualMachine
	sock     *vz.VirtioSocketDevice
	bootTime time.Duration
}

func boot(o options) (*machine, error) {
	start := time.Now()
	cfg, err := buildConfig(o)
	if err != nil {
		return nil, err
	}
	vm, err := vz.NewVirtualMachine(cfg)
	if err != nil {
		return nil, fmt.Errorf("new vm: %w", err)
	}
	socks := vm.SocketDevices()
	if len(socks) == 0 {
		return nil, errors.New("no vsock device")
	}
	ln, err := socks[0].Listen(proto.HelloPort)
	if err != nil {
		return nil, fmt.Errorf("listen vsock %d: %w", proto.HelloPort, err)
	}
	defer ln.Close()
	if err := vm.Start(); err != nil {
		return nil, fmt.Errorf("start vm: %w", err)
	}
	if err := waitHello(ln, 10*time.Second); err != nil {
		_ = vm.Stop()
		return nil, fmt.Errorf("%w (see %s)", err, o.console)
	}
	return &machine{vm: vm, sock: socks[0], bootTime: time.Since(start)}, nil
}

func waitHello(ln *vz.VirtioSocketListener, timeout time.Duration) error {
	type result struct{ err error }
	ch := make(chan result, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			ch <- result{fmt.Errorf("accept hello: %w", err)}
			return
		}
		defer c.Close()
		_, _, err = proto.Read(c)
		ch <- result{err}
	}()
	select {
	case r := <-ch:
		return r.err
	case <-time.After(timeout):
		return errors.New("guest did not say hello in time")
	}
}

func (m *machine) shutdown() {
	if c, err := m.sock.Connect(proto.ExecPort); err == nil {
		_ = proto.Write(c, proto.TypePowerOff, nil)
		_ = c.Close()
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if m.vm.State() == vz.VirtualMachineStateStopped {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	if m.vm.CanStop() {
		_ = m.vm.Stop()
	}
}

func median(d []time.Duration) time.Duration {
	s := append([]time.Duration(nil), d...)
	for i := range s {
		for j := i + 1; j < len(s); j++ {
			if s[j] < s[i] {
				s[i], s[j] = s[j], s[i]
			}
		}
	}
	return s[len(s)/2].Round(time.Millisecond)
}

// startPorts binds the host side of every -p mapping, forwarding into d.
func startPorts(o options, d guestDialer) (*forwarder, error) {
	logger, err := hostLogger(o)
	if err != nil {
		return nil, err
	}
	return startForwards(o.ports, d, logger)
}

// startSockForwards binds every -sock host socket, forwarding into d.
func startSockForwards(o options, d guestDialer) (*forwarder, error) {
	logger, err := hostLogger(o)
	if err != nil {
		return nil, err
	}
	return startSocks(o.socks, d, logger)
}

func hostLogger(o options) (*log.Logger, error) {
	f, err := os.OpenFile(o.logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open log: %w", err)
	}
	return log.New(f, "", log.LstdFlags), nil
}

// dialGuest opens a vsock stream to sax-init's forward service.
func (m *machine) dialGuest() (net.Conn, error) {
	return m.sock.Connect(proto.ForwardPort)
}

const dockerMemMiB = 2048

// memFlagSet reports whether -mem was given explicitly.
func memFlagSet() bool {
	set := false
	flag.Visit(func(f *flag.Flag) { set = set || f.Name == "mem" })
	return set
}

// noImage (-image none) makes -cm ignore out/image and use the out/cm share,
// which is how build-image.sh builds a new image.
const noImage = "none"

// defaultShell is busybox sh in the guest image, else the initramfs's ss.
func defaultShell(o options) []string {
	if o.image != "" {
		return []string{"/bin/sh", "-l"}
	}
	return []string{"/bin/ss"}
}

// applyCMDefaults turns on networking and forwards both daemon sockets to
// out/. With the guest image (out/image/rootfs.erofs) the daemons come from
// the image and state persists on out/data.img; without it they come from
// out/cm shared read-only at /opt/cm and state lives in RAM.
func applyCMDefaults(o *options, outDir, runDir string) {
	o.net = true
	if !memFlagSet() {
		o.memMiB = dockerMemMiB
	}
	switch o.image {
	case noImage:
		o.image = ""
	case "":
		if img := filepath.Join(outDir, "image", "rootfs.erofs"); fileExists(img) {
			o.image = img
		}
	}
	if o.image != "" && o.data == "" {
		o.data = filepath.Join(runDir, "data.img")
	}
	if o.image == "" {
		o.mounts = append(o.mounts, mountSpec{Host: filepath.Join(outDir, "cm"), Guest: "/opt/cm", ReadOnly: true})
	}
	for _, s := range []sockSpec{
		{HostPath: filepath.Join(runDir, "containerd.sock"), GuestPath: "/run/containerd/containerd.sock"},
		{HostPath: filepath.Join(runDir, "buildkitd.sock"), GuestPath: "/run/buildkit/buildkitd.sock"},
		{HostPath: filepath.Join(runDir, "docker.sock"), GuestPath: "/run/sax/engine.sock"},
	} {
		if !hasHostSock(o.socks, s.HostPath) {
			o.socks = append(o.socks, s)
		}
	}
}

func fileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

func hasHostSock(l sockList, p string) bool {
	for _, s := range l {
		if s.HostPath == p {
			return true
		}
	}
	return false
}

// applyDockerDefaults turns on networking, shares the static Docker binaries
// read-only at /opt/docker, and raises memory unless -mem was given
// (image layers live in guest RAM for now).
func applyDockerDefaults(o *options, outDir string) {
	o.net = true
	if !memFlagSet() {
		o.memMiB = dockerMemMiB
	}
	o.mounts = append(o.mounts, mountSpec{Host: filepath.Join(outDir, "docker"), Guest: "/opt/docker", ReadOnly: true})
}
