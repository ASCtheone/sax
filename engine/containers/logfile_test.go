package containers

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asc/sax/engine/api"
)

func TestLogFileRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c-json.log")
	l, err := openLog(path)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Unix(1000, 0)
	tick := 0
	l.now = func() time.Time { tick++; return t0.Add(time.Duration(tick) * time.Second) }
	out, errw := l.stream("stdout"), l.stream("stderr")
	_, _ = out.Write([]byte("hel"))
	_, _ = out.Write([]byte("lo\nwor"))
	_, _ = errw.Write([]byte("oops\n"))
	_, _ = out.Write([]byte(strings.Repeat("x", logLineMax+5)))
	out.Flush()
	out.Flush()
	_ = l.Close()

	all, err := readLog(path, api.LogsOptions{Stdout: true, Stderr: true, Tail: -1}, -1)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, e := range all {
		lines = append(lines, e.Stream+":"+string(e.Line[:min(len(e.Line), 8)]))
	}
	want := "stdout:hello\n|stderr:oops\n|stdout:worxxxxx|stdout:xxxxxxxx"
	if strings.Join(lines, "|") != want {
		t.Fatalf("lines = %q", lines)
	}
	if len(all[2].Line) != logLineMax {
		t.Fatalf("split line length = %d", len(all[2].Line))
	}
	only, _ := readLog(path, api.LogsOptions{Stderr: true, Tail: -1}, -1)
	if len(only) != 1 || only[0].Stream != "stderr" {
		t.Fatalf("stderr only = %+v", only)
	}
	tail, _ := readLog(path, api.LogsOptions{Stdout: true, Stderr: true, Tail: 1}, -1)
	if len(tail) != 1 || tail[0].Line[0] != 'x' {
		t.Fatalf("tail = %+v", tail)
	}
	since, _ := readLog(path, api.LogsOptions{Stdout: true, Stderr: true, Tail: -1, Since: t0.Add(2 * time.Second), Until: t0.Add(3 * time.Second)}, -1)
	if len(since) != 2 {
		t.Fatalf("since/until = %d entries", len(since))
	}
	none, err := readLog(filepath.Join(t.TempDir(), "missing"), api.LogsOptions{Stdout: true, Tail: -1}, -1)
	if err != nil || len(none) != 0 {
		t.Fatalf("missing log = %v %v", none, err)
	}
}

func TestLogFollow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f.log")
	l, _ := openLog(path)
	w := l.stream("stdout")
	_, _ = w.Write([]byte("before\n"))
	wake, off, stop, ok := l.follow()
	if !ok {
		t.Fatal("follow refused")
	}
	ch, end := tailLog(path, off, wake, api.LogsOptions{Stdout: true}, stop)
	_, _ = w.Write([]byte("after\n"))
	old, _ := readLog(path, api.LogsOptions{Stdout: true, Tail: -1}, off)
	if len(old) != 1 || string(old[0].Line) != "before\n" {
		t.Fatalf("old = %+v", old)
	}
	if e := <-ch; string(e.Line) != "after\n" {
		t.Fatalf("followed = %q", e.Line)
	}
	end()
	end()
	for range ch {
	}
	wake2, _, _, _ := l.follow()
	_ = l.Close()
	if _, open := <-wake2; open {
		t.Fatal("close must end followers")
	}
	if _, _, _, ok := l.follow(); ok {
		t.Fatal("follow after close")
	}
}

// A follower that reads nothing while thousands of lines are written must
// still get all of them, then end when the log closes.
func TestLogFollowerLagsWithoutLoss(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.log")
	l, _ := openLog(path)
	wake, off, stop, _ := l.follow()
	ch, end := tailLog(path, off, wake, api.LogsOptions{Stdout: true, Stderr: true}, stop)
	defer end()
	w := l.stream("stdout")
	const lines = 5000
	for i := 0; i < lines; i++ {
		_, _ = w.Write([]byte("x\n"))
	}
	_ = l.Close()
	n := 0
	for range ch {
		n++
	}
	if n != lines {
		t.Fatalf("follower got %d of %d lines", n, lines)
	}
}
