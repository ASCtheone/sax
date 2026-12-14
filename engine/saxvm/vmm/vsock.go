package vmm

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"
)

// handshakeTimeout bounds the CONNECT exchange with the VMM.
const handshakeTimeout = 5 * time.Second

// Dial connects to a guest vsock port through Cloud Hypervisor's hybrid vsock
// socket: "CONNECT <port>\n", answered by "OK <host port>\n".
func Dial(ctx context.Context, sock string, port uint32) (net.Conn, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", sock)
	if err != nil {
		return nil, fmt.Errorf("vsock: %w", err)
	}
	_ = c.SetDeadline(time.Now().Add(handshakeTimeout))
	if _, err := fmt.Fprintf(c, "CONNECT %d\n", port); err != nil {
		c.Close()
		return nil, fmt.Errorf("vsock connect %d: %w", port, err)
	}
	line, err := readLine(c, 64)
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("vsock connect %d: %w", port, err)
	}
	if !strings.HasPrefix(line, "OK ") {
		c.Close()
		return nil, fmt.Errorf("vsock connect %d: %q", port, line)
	}
	_ = c.SetDeadline(time.Time{})
	return c, nil
}

// readLine reads up to '\n' one byte at a time, so nothing after the line is
// consumed from the stream.
func readLine(c net.Conn, max int) (string, error) {
	var b []byte
	one := make([]byte, 1)
	for len(b) < max {
		if _, err := c.Read(one); err != nil {
			return "", err
		}
		if one[0] == '\n' {
			return string(b), nil
		}
		b = append(b, one[0])
	}
	return "", fmt.Errorf("handshake line longer than %d bytes", max)
}

// Listen accepts guest connections to a host vsock port: Cloud Hypervisor
// forwards them to "<sock>_<port>".
func Listen(sock string, port uint32) (net.Listener, error) {
	return net.Listen("unix", fmt.Sprintf("%s_%d", sock, port))
}
