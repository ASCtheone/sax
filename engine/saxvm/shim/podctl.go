package shim

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/asc/sax/engine/saxvm/proto"
)

// controlWriteTimeout bounds a write on the control connection: a guest
// that stops reading must not hang the host (PowerOff on Delete).
const controlWriteTimeout = 2 * time.Second

// ctlReply is the agent's answer to a control request (TypeOK or
// TypeError).
type ctlReply struct {
	typ byte
	b   []byte
}

// routeReply hands a reply to the request waiting for it. The guest is
// untrusted: one nobody waits for is dropped, never queued without bound.
func routeReply(replies chan ctlReply, typ byte, b []byte) {
	select {
	case replies <- ctlReply{typ: typ, b: b}:
	default:
	}
}

// ctlCaller sends control requests that the agent answers, one at a time.
type ctlCaller struct {
	ctl     net.Conn
	wmu     *sync.Mutex // writes to ctl, shared with the other senders
	replies chan ctlReply
	done    <-chan struct{} // the VM is gone
	timeout time.Duration
	mu      sync.Mutex // one request at a time
}

// call sends typ with v as JSON and waits for the agent's answer.
func (c *ctlCaller) call(ctx context.Context, typ byte, v any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for drained := false; !drained; { // a stale answer isn't this one's
		select {
		case <-c.replies:
		default:
			drained = true
		}
	}
	c.wmu.Lock()
	_ = c.ctl.SetWriteDeadline(time.Now().Add(controlWriteTimeout))
	err := proto.WriteJSON(c.ctl, typ, v)
	c.wmu.Unlock()
	if err != nil {
		return fmt.Errorf("reach the VM's agent: %w", err)
	}
	t := time.NewTimer(c.timeout)
	defer t.Stop()
	select {
	case r := <-c.replies:
		if r.typ != proto.TypeOK {
			return errors.New(string(r.b))
		}
		return nil
	case <-c.done:
		return errors.New("the VM is gone")
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return errors.New("the VM's agent didn't answer")
	}
}
