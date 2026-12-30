//go:build linux

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Services are long-running programs that other sax modules install in
// the machine (sax k's node agent): one JSON file each in servicesDir,
// {"argv": [...], "env": [...]}, on the data disk so they start again at
// every boot. sax-init starts each one, restarts it when it exits, picks
// up new and changed files, and stops one whose file is removed. Its
// output goes to NAME.log beside the file.

const (
	servicesDir     = "/var/lib/sax/services"
	servicesScan    = 3 * time.Second
	serviceRestart  = 5 * time.Second
	serviceLogLimit = 16 << 20 // a log over this is started over
)

type serviceSpec struct {
	Argv []string `json:"argv"`
	Env  []string `json:"env,omitempty"`
}

// supervisor runs the services of one directory.
type supervisor struct {
	dir     string
	scan    time.Duration
	restart time.Duration
	start   func(*exec.Cmd) error // startTracked's, in tests cmd.Start
	done    func(*exec.Cmd)

	mu      sync.Mutex
	running map[string]*service
}

type service struct {
	spec serviceSpec
	stop chan struct{}
}

func newSupervisor(dir string) *supervisor {
	return &supervisor{dir: dir, scan: servicesScan, restart: serviceRestart,
		start: func(c *exec.Cmd) error { return startTracked(c, c.Start) }, done: untrack,
		running: map[string]*service{}}
}

// run scans the directory every scan, until stop closes.
func (s *supervisor) run(stop <-chan struct{}) {
	t := time.NewTicker(s.scan)
	defer t.Stop()
	for {
		s.sync()
		select {
		case <-stop:
			s.stopAll()
			return
		case <-t.C:
		}
	}
}

// specs is the services the directory names.
func (s *supervisor) specs() map[string]serviceSpec {
	out := map[string]serviceSpec{}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return out
	}
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || e.IsDir() || strings.HasPrefix(name, ".") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(s.dir, e.Name()))
		if err != nil {
			continue
		}
		var sp serviceSpec
		if err := json.Unmarshal(b, &sp); err != nil || len(sp.Argv) == 0 || !filepath.IsAbs(sp.Argv[0]) {
			logf("service %s: not a service (%v): skipped", name, err)
			continue
		}
		out[name] = sp
	}
	return out
}

// sync starts new services, restarts changed ones, stops removed ones.
func (s *supervisor) sync() {
	want := s.specs()
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, sv := range s.running {
		if sp, ok := want[name]; !ok || !sameSpec(sp, sv.spec) {
			close(sv.stop)
			delete(s.running, name)
		}
	}
	for name, sp := range want {
		if _, ok := s.running[name]; ok {
			continue
		}
		sv := &service{spec: sp, stop: make(chan struct{})}
		s.running[name] = sv
		go s.keep(name, sv)
	}
}

func sameSpec(a, b serviceSpec) bool {
	return slices.Equal(a.Argv, b.Argv) && slices.Equal(a.Env, b.Env)
}

func (s *supervisor) stopAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, sv := range s.running {
		close(sv.stop)
		delete(s.running, name)
	}
}

// keep runs a service until its stop closes, again each time it exits.
func (s *supervisor) keep(name string, sv *service) {
	for {
		err := s.once(name, sv)
		logf("service %s exited: %v", name, err)
		select {
		case <-sv.stop:
			return
		case <-time.After(s.restart):
		}
	}
}

// once runs the service once: until it exits, or until stop, when it is
// sent SIGTERM, then SIGKILL after 10 s.
func (s *supervisor) once(name string, sv *service) error {
	logPath := filepath.Join(s.dir, name+".log")
	if st, err := os.Stat(logPath); err == nil && st.Size() > serviceLogLimit {
		_ = os.Rename(logPath, logPath+".1")
	}
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	cmd := exec.Command(sv.spec.Argv[0], sv.spec.Argv[1:]...)
	cmd.Env = append([]string{"PATH=" + guestPath, "HOME=/root"}, sv.spec.Env...)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := s.start(cmd); err != nil {
		return fmt.Errorf("start: %w", err)
	}
	logf("service %s started (pid %d)", name, cmd.Process.Pid)
	exited := make(chan error, 1)
	go func() { err := cmd.Wait(); s.done(cmd); exited <- err }()
	select {
	case err := <-exited:
		return err
	case <-sv.stop:
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case err := <-exited:
			return err
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			return <-exited
		}
	}
}

// startServices supervises the machine's services, when it has a data
// disk to keep them on.
func startServices() error {
	if !hasDataDisk() {
		return nil
	}
	if err := os.MkdirAll(servicesDir, 0o700); err != nil {
		return err
	}
	go newSupervisor(servicesDir).run(nil)
	return nil
}
