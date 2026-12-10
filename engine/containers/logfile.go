package containers

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/asc/sax/engine/api"
)

// logLineMax splits overlong lines like dockerd's json-file driver.
const logLineMax = 16 << 10

// jsonLine is one record of Docker's json-file log format.
type jsonLine struct {
	Log    string    `json:"log"`
	Stream string    `json:"stream"`
	Time   time.Time `json:"time"`
}

// logFile appends container output as json-file records.
type logFile struct {
	mu     sync.Mutex
	f      *os.File
	closed bool
	now    func() time.Time
}

func openLog(path string) (*logFile, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open container log: %w", err)
	}
	return &logFile{f: f, now: time.Now}, nil
}

// Close closes the file; later writes are dropped.
func (l *logFile) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	l.closed = true
	return l.f.Close()
}

// stream returns a writer for stdout or stderr that emits whole lines.
func (l *logFile) stream(name string) *lineWriter {
	return &lineWriter{log: l, stream: name}
}

func (l *logFile) write(stream string, line []byte) {
	raw, _ := json.Marshal(jsonLine{Log: string(line), Stream: stream, Time: l.now().UTC()})
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	_, _ = l.f.Write(append(raw, '\n'))
}

// lineWriter buffers partial lines; Flush writes what is left.
type lineWriter struct {
	mu     sync.Mutex
	log    *logFile
	stream string
	buf    []byte
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			break
		}
		w.log.write(w.stream, w.buf[:i+1])
		w.buf = w.buf[i+1:]
	}
	for len(w.buf) >= logLineMax {
		w.log.write(w.stream, w.buf[:logLineMax])
		w.buf = w.buf[logLineMax:]
	}
	return len(p), nil
}

func (w *lineWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > 0 {
		w.log.write(w.stream, w.buf)
		w.buf = nil
	}
}

// readLog returns the entries of a json-file log that match o.
func readLog(path string, o api.LogsOptions) ([]api.LogEntry, error) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return []api.LogEntry{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open container log: %w", err)
	}
	defer f.Close()
	var out []api.LogEntry
	r := bufio.NewReaderSize(f, 64<<10)
	for {
		raw, err := r.ReadBytes('\n')
		if len(raw) > 0 {
			if e, ok := parseLogLine(raw, o); ok {
				out = append(out, e)
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read container log: %w", err)
		}
	}
	if o.Tail >= 0 && len(out) > o.Tail {
		out = out[len(out)-o.Tail:]
	}
	return out, nil
}

func parseLogLine(raw []byte, o api.LogsOptions) (api.LogEntry, bool) {
	var l jsonLine
	if json.Unmarshal(raw, &l) != nil {
		return api.LogEntry{}, false
	}
	if (l.Stream == "stdout" && !o.Stdout) || (l.Stream == "stderr" && !o.Stderr) {
		return api.LogEntry{}, false
	}
	if (!o.Since.IsZero() && l.Time.Before(o.Since)) || (!o.Until.IsZero() && l.Time.After(o.Until)) {
		return api.LogEntry{}, false
	}
	return api.LogEntry{Stream: l.Stream, Time: l.Time, Line: []byte(l.Log)}, true
}
