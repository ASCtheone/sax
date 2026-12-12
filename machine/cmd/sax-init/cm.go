//go:build linux

package main

import (
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/vishvananda/netlink"
)

const (
	cmBinDir       = "/opt/cm" // shared read-only from the host (out/cm)
	containerdSock = "/run/containerd/containerd.sock"
	engineSock     = "/run/sax/engine.sock" // Docker API, forwarded to the host as docker.sock
	engineInitrd   = "/bin/sax-engine"      // shipped in the initrd
	engineImage    = "/usr/local/bin/sax-engine"
	buildkitSock   = "/run/buildkit/buildkitd.sock"
	cmNamespace    = "sax"
)

// daemon is one long-running guest service started by sax-init.
type daemon struct {
	name    string
	argv    []string
	env     []string
	sock    string
	logPath string
	timeout time.Duration
}

// start runs the daemon, logs to logPath and waits for its socket.
func (d daemon) start() error {
	if _, err := os.Stat(d.argv[0]); err != nil {
		return fmt.Errorf("%s not found: %w", d.argv[0], err)
	}
	logFile, err := os.Create(d.logPath)
	if err != nil {
		return fmt.Errorf("create %s: %w", d.logPath, err)
	}
	t0 := time.Now()
	cmd := exec.Command(d.argv[0], d.argv[1:]...)
	cmd.Env = d.env
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := startTracked(cmd, cmd.Start); err != nil {
		logFile.Close()
		return fmt.Errorf("start %s: %w", d.name, err)
	}
	go func() { _ = cmd.Wait(); untrack(cmd); logf("%s exited: %v", d.name, cmd.ProcessState) }()
	if err := waitForSocket(d.sock, d.timeout); err != nil {
		return fmt.Errorf("%s not ready (see %s): %w", d.name, d.logPath, err)
	}
	logf("%s ready in %v", d.name, time.Since(t0).Round(time.Millisecond))
	return nil
}

// imageBinDir holds containerd/buildkitd in the guest root image.
const imageBinDir = "/usr/local/bin"

// cmBinaries prefers the root image's binaries over the /opt/cm share.
func cmBinaries() string {
	if _, err := os.Stat(imageBinDir + "/containerd"); err == nil {
		return imageBinDir
	}
	return cmBinDir
}

// engineBinary is the engine copied into the root image, else the initrd's.
func engineBinary() string {
	if _, err := os.Stat(engineImage); err == nil {
		return engineImage
	}
	return engineInitrd
}

// hostGatewayLabel tells buildx the address --add-host NAME:host-gateway
// means, as dockerd's builder does: the guest's default gateway, which is
// the Mac. None when the guest has no default route.
func hostGatewayLabel() []string {
	routes, err := netlink.RouteList(nil, netlink.FAMILY_V4)
	if err != nil {
		return nil
	}
	for _, r := range routes {
		if isDefaultRoute(r) && r.Gw != nil {
			return []string{"--containerd-worker-labels=org.mobyproject.buildkit.worker.moby.host-gateway-ip=" + r.Gw.String()}
		}
	}
	return nil
}

// isDefaultRoute: netlink gives the default route a nil destination or,
// in newer versions, 0.0.0.0/0.
func isDefaultRoute(r netlink.Route) bool {
	if r.Dst == nil {
		return true
	}
	ones, _ := r.Dst.Mask.Size()
	return ones == 0 && r.Dst.IP.IsUnspecified()
}

// wslMode: sax-init runs in a WSL distro (sax-init wsl), not as a VM's
// PID 1: the container machine is what it is there for.
var wslMode bool

// cmEnabled: start the container machine (sax.cm=1 on the VM's cmdline).
func cmEnabled() bool { return wslMode || cmdlineValue("sax.cm") == "1" }

// startCM runs containerd, buildkitd on its containerd worker, then the
// sax engine (Docker API), when
// sax.cm=1. State is on the data disk when there is one, else in RAM.
func startCM() error {
	if !cmEnabled() {
		return nil
	}
	for _, dir := range []string{"/var/lib/containerd", "/var/lib/buildkit", "/run/containerd", "/run/buildkit"} {
		if err := os.MkdirAll(dir, 0o711); err != nil {
			return fmt.Errorf("mkdir %s: %w", dir, err)
		}
	}
	bin := cmBinaries()
	env := []string{"PATH=" + guestPath, "HOME=/root"}
	daemons := []daemon{
		{
			name: "containerd",
			argv: []string{bin + "/containerd",
				"--address", containerdSock, "--root", "/var/lib/containerd", "--state", "/run/containerd"},
			env: env, sock: containerdSock, logPath: "/run/containerd.log", timeout: 30 * time.Second,
		},
		{
			name: "buildkitd",
			argv: append([]string{bin + "/buildkitd",
				"--addr", "unix://" + buildkitSock, "--root", "/var/lib/buildkit",
				"--oci-worker=false", "--containerd-worker=true",
				"--containerd-worker-addr=" + containerdSock,
				"--containerd-worker-namespace=" + cmNamespace,
				"--containerd-worker-net=host",
				// as dockerd's builder: docker build --network host works
				"--allow-insecure-entitlement=network.host"}, hostGatewayLabel()...),
			// HTTP/2 downloads (Dockerfile ADD from GitHub's CDN) fail through
			// the VZ NAT with PROTOCOL_ERROR; HTTP/1.1 works.
			env: append(env, "GODEBUG=http2client=0"), sock: buildkitSock, logPath: "/run/buildkitd.log", timeout: 30 * time.Second,
		},
	}
	engineArgs := []string{engineBinary(), "--listen", engineSock, "--containerd", containerdSock,
		"--namespace", cmNamespace, "--root", "/var/lib/sax/engine", "--buildkit", "unix://" + buildkitSock}
	if wslMode {
		// the clients are on Windows; the bridge is the machine's own
		// (\\wsl.localhost\DISTRO\... paths name this distro by WSL_DISTRO_NAME)
		engineArgs = append(engineArgs, "--host-paths", "wsl:"+os.Getenv("WSL_DISTRO_NAME"), "--bridge", wslBridge)
	}
	daemons = append(daemons, daemon{
		name: "sax-engine",
		argv: engineArgs,
		env:  env, sock: engineSock, logPath: "/run/sax-engine.log", timeout: 30 * time.Second,
	})
	for _, d := range daemons {
		if err := d.start(); err != nil {
			return err
		}
	}
	return nil
}
