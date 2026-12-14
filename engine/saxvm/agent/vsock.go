//go:build linux

package agent

import (
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

const hostCID = 2

func vsockFile(fd int, name string) (*os.File, error) {
	if err := unix.SetNonblock(fd, true); err != nil {
		unix.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

// dialTimeout bounds the agent's connect to the host. The shim's own wait
// (helloTimeout, from before the VM boots) ends first and kills the VM, so
// this only has to outlast a slow accept. Linux's default, 2 s, is too
// short when the VM runs nested (saxvm in the Mac's machine): the host
// accepts, the guest gives up, and the shim writes the setup into a
// connection nobody reads.
const dialTimeout = 10 * time.Second

func vsockDial(port uint32) (*os.File, error) {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("vsock socket: %w", err)
	}
	tv := unix.NsecToTimeval(dialTimeout.Nanoseconds())
	if err := unix.SetsockoptTimeval(fd, unix.AF_VSOCK, unix.SO_VM_SOCKETS_CONNECT_TIMEOUT, &tv); err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("vsock connect timeout: %w", err)
	}
	if err := unix.Connect(fd, &unix.SockaddrVM{CID: hostCID, Port: port}); err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("vsock connect %d: %w", port, err)
	}
	return vsockFile(fd, "vsock-ctl")
}

// vsockListener is a blocking AF_VSOCK listener.
type vsockListener int

func vsockListen(port uint32) (vsockListener, error) {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return -1, fmt.Errorf("vsock socket: %w", err)
	}
	if err := unix.Bind(fd, &unix.SockaddrVM{CID: unix.VMADDR_CID_ANY, Port: port}); err != nil {
		unix.Close(fd)
		return -1, fmt.Errorf("vsock bind %d: %w", port, err)
	}
	if err := unix.Listen(fd, 16); err != nil {
		unix.Close(fd)
		return -1, fmt.Errorf("vsock listen %d: %w", port, err)
	}
	return vsockListener(fd), nil
}

// accept returns the next connection from the host. A connection from
// inside the VM (vsock loopback) is closed: only the host runs processes.
func (l vsockListener) accept() (*os.File, error) {
	for {
		nfd, sa, err := unix.Accept4(int(l), unix.SOCK_CLOEXEC)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !fromHost(sa) {
			unix.Close(nfd)
			logf("refused a vsock connection from %v", sa)
			continue
		}
		return vsockFile(nfd, "vsock-proc")
	}
}

func fromHost(sa unix.Sockaddr) bool {
	vm, ok := sa.(*unix.SockaddrVM)
	return ok && vm.CID == hostCID
}
