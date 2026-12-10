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

	all, err := readLog(path, api.LogsOptions{Stdout: true, Stderr: true, Tail: -1})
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
	only, _ := readLog(path, api.LogsOptions{Stderr: true, Tail: -1})
	if len(only) != 1 || only[0].Stream != "stderr" {
		t.Fatalf("stderr only = %+v", only)
	}
	tail, _ := readLog(path, api.LogsOptions{Stdout: true, Stderr: true, Tail: 1})
	if len(tail) != 1 || tail[0].Line[0] != 'x' {
		t.Fatalf("tail = %+v", tail)
	}
	since, _ := readLog(path, api.LogsOptions{Stdout: true, Stderr: true, Tail: -1, Since: t0.Add(2 * time.Second), Until: t0.Add(3 * time.Second)})
	if len(since) != 2 {
		t.Fatalf("since/until = %d entries", len(since))
	}
	none, err := readLog(filepath.Join(t.TempDir(), "missing"), api.LogsOptions{Stdout: true, Tail: -1})
	if err != nil || len(none) != 0 {
		t.Fatalf("missing log = %v %v", none, err)
	}
}
