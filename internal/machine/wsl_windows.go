//go:build windows

package machine

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

const wslStopTimeout = 30 * time.Second

func init() {
	unregisterWSL = unregisterDistro
	afterKill = func(name string) { terminateDistro(WSLDistro(name)) }
}

// terminateDistro ends every process of distro (its daemons included).
func terminateDistro(distro string) {
	if _, err := wslOutput("--terminate", distro); err != nil {
		log.Print(err)
	}
}

// wslExe runs wsl.exe without a console window, with UTF-8 output.
func wslExe(args ...string) *exec.Cmd {
	cmd := exec.Command("wsl.exe", args...)
	cmd.Env = append(os.Environ(), "WSL_UTF8=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	return cmd
}

func wslOutput(args ...string) (string, error) {
	out, err := wslExe(args...).CombinedOutput()
	s := strings.TrimSpace(strings.Join(parseWSLList(out), "\n"))
	if err != nil {
		return s, fmt.Errorf("wsl %s: %w: %s", strings.Join(args, " "), err, s)
	}
	return s, nil
}

func distroRegistered(distro string) (bool, error) {
	out, err := wslExe("--list", "--quiet").CombinedOutput()
	if err != nil {
		// with no distros at all, wsl --list fails saying so; any other
		// failure (the service, an update) must not read as "not there"
		var ee *exec.ExitError
		if errors.As(err, &ee) && strings.Contains(strings.ToLower(string(out)), "no installed distributions") {
			return false, nil
		}
		return false, fmt.Errorf("wsl --list: %w: %s (is WSL installed? wsl --install --no-distribution)",
			err, strings.TrimSpace(strings.Join(parseWSLList(out), " ")))
	}
	return slices.Contains(parseWSLList(out), distro), nil
}

func unregisterDistro(distro string) error {
	ok, err := distroRegistered(distro)
	if err != nil || !ok {
		return err
	}
	_, err = wslOutput("--unregister", distro)
	return err
}

// RunWSLDaemon is the helper of machine name on Windows (sax cm machine
// wsl-daemon): it imports the distro from image on first use, runs the
// container machine in it, serves its sockets on named pipes and
// publishes machine.json in state, until the stop event or the distro
// ends.
func RunWSLDaemon(state, name, image string) error {
	if err := ValidName(name); err != nil {
		return err
	}
	t0 := time.Now()
	distro := WSLDistro(name)
	stop, err := stopEvent()
	if err != nil {
		return err
	}
	defer windows.CloseHandle(stop)
	stopped := make(chan struct{})
	go func() { _, _ = windows.WaitForSingleObject(stop, windows.INFINITE); close(stopped) }()
	ok, err := distroRegistered(distro)
	if err != nil {
		return err
	}
	if ok {
		// a clean start: whatever a killed helper left running goes
		terminateDistro(distro)
	} else {
		log.Printf("importing %s from %s", distro, image)
		if _, err := wslOutput("--import", distro, filepath.Join(state, wslDir), image, "--version", "2"); err != nil {
			return err
		}
	}
	agent := wslExe(wslRun(distro, "wsl", name)...)
	agent.Stderr = os.Stderr
	stdout, err := agent.StdoutPipe()
	if err != nil {
		return err
	}
	if err := agent.Start(); err != nil {
		return fmt.Errorf("start sax-init in %s: %w", distro, err)
	}
	exited := make(chan error, 1)
	if err := waitReady(stdout, exited, stopped, agent); err != nil {
		_ = agent.Process.Kill()
		terminateDistro(distro)
		if errors.Is(err, errStopped) {
			return nil
		}
		return err
	}
	st := Status{PID: os.Getpid(), Started: time.Now(), BootMS: time.Since(t0).Milliseconds(), Sockets: map[string]string{}}
	var listeners []net.Listener
	closeListeners := func() { // first when stopping: no relay may start the distro again
		for _, ln := range listeners {
			ln.Close()
		}
		listeners = nil
	}
	defer closeListeners()
	for key, sock := range wslSockets {
		pipe := wslPipe(name, key)
		ln, err := listenPipe(pipe)
		if err != nil {
			closeListeners()
			stopDistro(distro, agent, exited)
			return err
		}
		listeners = append(listeners, ln)
		go servePipe(ln, distro, sock)
		st.Sockets[key] = pipe
	}
	statusPath := filepath.Join(state, statusFile)
	if err := writeStatus(statusPath, st); err != nil {
		closeListeners()
		stopDistro(distro, agent, exited)
		return err
	}
	defer os.Remove(statusPath)
	log.Printf("%s ready in %v", distro, time.Since(t0).Round(time.Millisecond))
	select {
	case err := <-exited:
		closeListeners()
		terminateDistro(distro) // its daemons may outlive it
		return fmt.Errorf("sax-init in %s exited: %v", distro, err)
	case <-stopped:
		log.Printf("stopping %s", distro)
		closeListeners()
		stopDistro(distro, agent, exited)
		return nil
	}
}

// stopEvent creates the event terminate sets to stop this helper.
func stopEvent() (windows.Handle, error) {
	name, err := windows.UTF16PtrFromString(stopEventName(os.Getpid()))
	if err != nil {
		return 0, err
	}
	h, err := windows.CreateEvent(nil, 1, 0, name)
	if err != nil {
		return 0, fmt.Errorf("create stop event: %w", err)
	}
	return h, nil
}

// errStopped: the helper was asked to stop while it started.
var errStopped = errors.New("stopped")

// waitReady copies sax-init's output to the log until it says ready.
func waitReady(stdout io.Reader, exited chan error, stopped <-chan struct{}, agent *exec.Cmd) error {
	ready := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(stdout)
		said := false
		for sc.Scan() {
			if !said && strings.TrimSpace(sc.Text()) == "ready" {
				said = true
				close(ready)
				continue
			}
			log.Print(sc.Text())
		}
		exited <- agent.Wait()
	}()
	select {
	case <-ready:
		return nil
	case err := <-exited:
		return fmt.Errorf("sax-init exited before it was ready: %v", err)
	case <-stopped:
		return errStopped
	case <-time.After(wslReadyTimeout):
		return fmt.Errorf("sax-init was not ready in %v", wslReadyTimeout)
	}
}

// stopDistro asks sax-init to stop the daemons, then ends the distro.
func stopDistro(distro string, agent *exec.Cmd, exited <-chan error) {
	if out, err := wslExe(wslRun(distro, "stop")...).CombinedOutput(); err != nil {
		log.Printf("sax-init stop: %v: %s", err, out)
	}
	select {
	case <-exited:
	case <-time.After(wslStopTimeout):
		_ = agent.Process.Kill()
	}
	terminateDistro(distro)
}

// listenPipe listens on a named pipe only this user (and SYSTEM and the
// administrators) may open: the engine is root in the machine.
func listenPipe(path string) (net.Listener, error) {
	tok := windows.GetCurrentProcessToken()
	u, err := tok.GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("current user: %w", err)
	}
	sddl := "D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;GA;;;" + u.User.Sid.String() + ")"
	ln, err := winio.ListenPipe(path, &winio.PipeConfig{
		SecurityDescriptor: sddl,
		MessageMode:        true, // as dockerd: clients half-close with CloseWrite
		InputBufferSize:    65536,
		OutputBufferSize:   65536,
	})
	if err != nil {
		return nil, fmt.Errorf("listen %s: %w", path, err)
	}
	return ln, nil
}

// servePipe relays each connection to sock in the distro through
// sax-init dial.
func servePipe(ln net.Listener, distro, sock string) {
	for {
		c, err := ln.Accept()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) && !errors.Is(err, winio.ErrPipeListenerClosed) {
				log.Printf("accept: %v", err)
			}
			return
		}
		go relayPipe(c, distro, sock)
	}
}

func relayPipe(c net.Conn, distro, sock string) {
	defer c.Close()
	cmd := wslExe(wslRun(distro, "dial", sock)...)
	cmd.Stdout = c
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		log.Printf("relay %s: %v", sock, err)
		return
	}
	if err := cmd.Start(); err != nil {
		log.Printf("relay %s: %v", sock, err)
		return
	}
	go func() {
		_, _ = io.Copy(in, c) // ends at the client's CloseWrite or close
		in.Close()
	}()
	_ = cmd.Wait()
}

func writeStatus(path string, st Status) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, b)
}
