package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/cri-streaming/pkg/streaming/remotecommand"
	"k8s.io/streaming/pkg/httpstream/wsstream"
	utilexec "k8s.io/utils/exec"
)

// The exec channels of a WebSocket, by number.
const (
	wsStdin = iota
	wsStdout
	wsStderr
	wsError
	wsResize
)

// v5Protocol is kubectl's WebSocket exec protocol since 1.30: v4's, and
// a client can close stdin. kubelet's server stops at v4 (the API server
// translates); the agent speaks v5 itself.
const v5Protocol = "v5.channel.k8s.io"

// wsProtocols are the WebSocket exec protocols, newest first, and whether
// they say the status as JSON (v4 and v5) or as text.
var wsProtocols = []struct {
	name         string
	binary, json bool
}{
	{v5Protocol, true, true},
	{"v4." + wsstream.ChannelWebSocketProtocol, true, true},
	{"v4." + wsstream.Base64ChannelWebSocketProtocol, false, true},
	{wsstream.ChannelWebSocketProtocol, true, false},
	{wsstream.Base64ChannelWebSocketProtocol, false, false},
	{"", true, false},
}

// streamRun runs a command, or attaches, with the client's streams.
type streamRun func(ctx context.Context, in io.Reader, out, errOut io.WriteCloser, tty bool, resize <-chan remotecommand.TerminalSize) error

// execWebSocket runs an exec or an attach over a WebSocket.
func (a *Agent) execWebSocket(w http.ResponseWriter, r *http.Request, opts *remotecommand.Options, run streamRun) {
	chans := []wsstream.ChannelType{channel(opts.Stdin, wsstream.ReadChannel), channel(opts.Stdout, wsstream.WriteChannel),
		channel(opts.Stderr, wsstream.WriteChannel), wsstream.WriteChannel, wsstream.ReadChannel}
	protos := map[string]wsstream.ChannelProtocolConfig{}
	jsonStatus := map[string]bool{}
	for _, p := range wsProtocols {
		protos[p.name] = wsstream.ChannelProtocolConfig{Binary: p.binary, Channels: chans}
		jsonStatus[p.name] = p.json
	}
	conn := wsstream.NewConn(protos)
	conn.SetIdleTimeout(execIdle)
	proto, streams, err := conn.Open(w, r)
	if err != nil {
		a.logf("%s: open the websocket: %v", r.URL.Path, err)
		return
	}
	defer conn.Close()
	// an empty frame first, as kubelet sends: the client knows it's open
	switch {
	case opts.Stdout:
		_, _ = streams[wsStdout].Write(nil)
	case opts.Stderr:
		_, _ = streams[wsStderr].Write(nil)
	default:
		_, _ = streams[wsError].Write(nil)
	}
	var in io.Reader
	var out, errOut io.WriteCloser
	if opts.Stdin {
		in = streams[wsStdin]
	}
	if opts.Stdout {
		out = streams[wsStdout]
	}
	if opts.Stderr {
		errOut = streams[wsStderr]
	}
	var resize chan remotecommand.TerminalSize
	if opts.TTY {
		resize = make(chan remotecommand.TerminalSize)
		go readSizes(streams[wsResize], resize)
	}
	err = run(r.Context(), in, out, errOut, opts.TTY, resize)
	writeExecStatus(streams[wsError], jsonStatus[proto], err)
}

func channel(used bool, t wsstream.ChannelType) wsstream.ChannelType {
	if used {
		return t
	}
	return wsstream.IgnoreChannel
}

// readSizes reads the terminal's sizes, JSON one after another.
func readSizes(r io.Reader, sizes chan<- remotecommand.TerminalSize) {
	defer close(sizes)
	dec := json.NewDecoder(r)
	for {
		var s remotecommand.TerminalSize
		if dec.Decode(&s) != nil {
			return
		}
		sizes <- s
	}
}

// writeExecStatus says how the command ended: v4 and later as a Status
// (an exit code as its cause), before v4 only an error's message.
func writeExecStatus(w io.Writer, asJSON bool, err error) {
	if !asJSON {
		if err != nil {
			_, _ = io.WriteString(w, err.Error())
		}
		return
	}
	st := metav1.Status{Status: metav1.StatusSuccess}
	var exit utilexec.CodeExitError
	switch {
	case errors.As(err, &exit):
		st = metav1.Status{Status: metav1.StatusFailure, Reason: remotecommand.NonZeroExitCodeReason, Message: err.Error(),
			Details: &metav1.StatusDetails{Causes: []metav1.StatusCause{{Type: remotecommand.ExitCodeCauseType, Message: strconv.Itoa(exit.Code)}}}}
	case err != nil:
		st = metav1.Status{Status: metav1.StatusFailure, Message: err.Error()}
	}
	b, _ := json.Marshal(st)
	_, _ = w.Write(b)
}
