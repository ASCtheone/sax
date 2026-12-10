package api

import (
	"encoding/binary"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// LogsOptions is GET /containers/{id}/logs. Tail -1 means all lines.
type LogsOptions struct {
	Stdout, Stderr bool
	Timestamps     bool
	Follow         bool
	Tail           int
	Since, Until   time.Time
}

// LogStream is the log so far and, when following, the lines still to
// come (closed when the container stops). Stop ends following early.
type LogStream struct {
	TTY     bool
	Entries []LogEntry
	Follow  <-chan LogEntry
	Stop    func()
}

// LogEntry is one logged line (Line keeps its newline).
type LogEntry struct {
	Stream string // stdout or stderr
	Time   time.Time
	Line   []byte
}

const (
	multiplexedType = "application/vnd.docker.multiplexed-stream"
	rawStreamType   = "application/vnd.docker.raw-stream"
	streamStdout    = 1
	streamStderr    = 2
)

func (s *Server) containerLogs(w http.ResponseWriter, r *http.Request, ref string) {
	o, err := parseLogsOptions(r.URL.Query())
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := s.streamContext(r)
	defer cancel()
	ls, err := s.backend.ContainerLogs(ctx, ref, o)
	if err != nil {
		writeErr(w, err)
		return
	}
	if ls.Stop != nil {
		defer ls.Stop()
	}
	ct := multiplexedType
	if ls.TTY {
		ct = rawStreamType
	}
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(http.StatusOK)
	write := func(e LogEntry) {
		line := e.Line
		if o.Timestamps {
			line = append([]byte(e.Time.UTC().Format(time.RFC3339Nano)+" "), line...)
		}
		if ls.TTY {
			_, _ = w.Write(line)
			return
		}
		_, _ = w.Write(frame(e.Stream, line))
	}
	for _, e := range ls.Entries {
		write(e)
	}
	flush(w)
	if ls.Follow == nil {
		return
	}
	for {
		select {
		case e, ok := <-ls.Follow:
			if !ok {
				return
			}
			write(e)
			flush(w)
		case <-ctx.Done():
			return
		}
	}
}

func flush(w http.ResponseWriter) {
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

// frame wraps p in Docker's 8-byte stream header.
func frame(stream string, p []byte) []byte {
	out := make([]byte, 8+len(p))
	out[0] = streamStdout
	if stream == "stderr" {
		out[0] = streamStderr
	}
	binary.BigEndian.PutUint32(out[4:8], uint32(len(p)))
	copy(out[8:], p)
	return out
}

func parseLogsOptions(q url.Values) (LogsOptions, error) {
	o := LogsOptions{
		Stdout: parseBool(q.Get("stdout")), Stderr: parseBool(q.Get("stderr")),
		Timestamps: parseBool(q.Get("timestamps")), Follow: parseBool(q.Get("follow")), Tail: -1,
	}
	if !o.Stdout && !o.Stderr {
		return o, fmt.Errorf("you must choose at least one stream")
	}
	if t := q.Get("tail"); t != "" && t != "all" {
		n, err := strconv.Atoi(t)
		if err != nil || n < 0 {
			return o, fmt.Errorf("invalid tail: %s", t)
		}
		o.Tail = n
	}
	var err error
	if o.Since, err = parseUnixTime(q.Get("since")); err != nil {
		return o, err
	}
	if o.Until, err = parseUnixTime(q.Get("until")); err != nil {
		return o, err
	}
	return o, nil
}

// parseUnixTime reads Docker's "seconds[.nanoseconds]" timestamps.
func parseUnixTime(s string) (time.Time, error) {
	if s == "" || s == "0" {
		return time.Time{}, nil
	}
	sec, frac, _ := strings.Cut(s, ".")
	n, err := strconv.ParseInt(sec, 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid timestamp: %s", s)
	}
	var nsec int64
	if frac != "" {
		frac = (frac + "000000000")[:9]
		if nsec, err = strconv.ParseInt(frac, 10, 64); err != nil {
			return time.Time{}, fmt.Errorf("invalid timestamp: %s", s)
		}
	}
	return time.Unix(n, nsec), nil
}
