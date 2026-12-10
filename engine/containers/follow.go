package containers

import (
	"bufio"
	"io"
	"os"
	"sync"

	"github.com/asc/sax/engine/api"
)

// tailLog streams the records appended to a json-file log after off,
// reading whenever wake fires, until wake is closed (the log closed) or
// stop is called. It reads whole lines only, so a record being written is
// picked up on the next wake-up.
func tailLog(path string, off int64, wake <-chan struct{}, o api.LogsOptions, unsubscribe func()) (<-chan api.LogEntry, func()) {
	out := make(chan api.LogEntry)
	done := make(chan struct{})
	var once sync.Once
	stop := func() {
		once.Do(func() {
			close(done)
			unsubscribe()
		})
	}
	go func() {
		defer close(out)
		f, err := os.Open(path)
		if err != nil {
			return
		}
		defer f.Close()
		t := tailer{f: f, off: off, o: o, out: out, done: done}
		for {
			select {
			case _, open := <-wake:
				if !t.drain() || !open {
					return
				}
			case <-done:
				return
			}
		}
	}()
	return out, stop
}

type tailer struct {
	f    *os.File
	off  int64
	o    api.LogsOptions
	out  chan<- api.LogEntry
	done <-chan struct{}
}

// drain sends every complete record past t.off; false means stop.
func (t *tailer) drain() bool {
	if _, err := t.f.Seek(t.off, io.SeekStart); err != nil {
		return false
	}
	r := bufio.NewReaderSize(t.f, 64<<10)
	for {
		raw, err := r.ReadBytes('\n')
		if err != nil { // EOF, possibly mid-record: retry from t.off later
			return err == io.EOF
		}
		t.off += int64(len(raw))
		e, ok := parseLogLine(raw, t.o)
		if !ok {
			continue
		}
		select {
		case t.out <- e:
		case <-t.done:
			return false
		}
	}
}
