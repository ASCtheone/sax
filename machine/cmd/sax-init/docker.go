//go:build linux

package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"time"

	"golang.org/x/sys/unix"
)

const (
	dockerBinDir  = "/opt/docker" // shared read-only from the host (out/docker)
	dockerSock    = "/run/docker.sock"
	dockerLog     = "/run/dockerd.log"
	dockerTimeout = 30 * time.Second
)

// guestPath is PATH for sax-init's children and dockerd.
const guestPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:" + dockerBinDir + ":" + cmBinDir

// mountCgroups mounts the unified cgroup v2 hierarchy and enables every
// controller for children, which dockerd/runc need.
func mountCgroups() error {
	const root = "/sys/fs/cgroup"
	if err := os.MkdirAll(root, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", root, err)
	}
	if err := unix.Mount("cgroup2", root, "cgroup2", 0, "nsdelegate"); err != nil {
		return fmt.Errorf("mount cgroup2: %w", err)
	}
	return nil
}

// startDocker runs dockerd when sax.docker=1 and waits for its socket.
func startDocker() error {
	if cmdlineValue("sax.docker") != "1" {
		return nil
	}
	if _, err := os.Stat(dockerBinDir + "/dockerd"); err != nil {
		return fmt.Errorf("dockerd not found in %s: %w", dockerBinDir, err)
	}
	if err := prepareDockerDirs(); err != nil {
		return err
	}
	logFile, err := os.Create(dockerLog)
	if err != nil {
		return fmt.Errorf("create %s: %w", dockerLog, err)
	}
	start := time.Now()
	cmd := exec.Command(dockerBinDir+"/dockerd",
		"--host=unix://"+dockerSock,
		"--data-root=/var/lib/docker",
		"--exec-root=/run/docker",
		"--iptables=false", "--ip6tables=false", // no iptables binary in the guest yet
	)
	// The root is a tmpfs (moveRootToTmpfs), so runc can pivot_root.
	cmd.Env = []string{"PATH=" + guestPath, "HOME=/root"}
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := startTracked(cmd, cmd.Start); err != nil {
		return fmt.Errorf("start dockerd: %w", err)
	}
	go func() { _ = cmd.Wait(); untrack(cmd); logf("dockerd exited: %v", cmd.ProcessState) }()
	if err := waitForSocket(dockerSock, dockerTimeout); err != nil {
		return fmt.Errorf("dockerd not ready (see %s): %w", dockerLog, err)
	}
	logf("dockerd ready in %v", time.Since(start).Round(time.Millisecond))
	return nil
}

func prepareDockerDirs() error {
	for _, d := range []string{"/var/lib/docker", "/run/docker", "/etc/docker", "/var/run"} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", d, err)
		}
	}
	// Without a data disk, image layers live in guest RAM.
	if !hasDataDisk() {
		if err := unix.Mount("tmpfs", "/var/lib/docker", "tmpfs", 0, "mode=0711"); err != nil {
			return fmt.Errorf("mount /var/lib/docker: %w", err)
		}
	}
	_ = os.Remove("/var/run/docker.sock")
	return os.Symlink(dockerSock, "/var/run/docker.sock")
}

func waitForSocket(path string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if c, err := net.DialTimeout("unix", path, 200*time.Millisecond); err == nil {
			c.Close()
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return errors.New("timeout waiting for " + path)
}
