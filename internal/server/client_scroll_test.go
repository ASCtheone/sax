//go:build !windows

package server

import (
	"fmt"
	"strings"
	"testing"
)

// scrollTest attaches a 100x30 client to a session whose only tab runs a
// quiet program; the test writes the "output" into the pane's terminal.
func scrollTest(t *testing.T) (*ClientConn, func(string)) {
	t.Helper()
	s := NewServer("scroll-test")
	s.InitTabs = []TabSpec{{Name: "app", Cmd: []string{"sleep", "60"}}}
	ms, err := s.ensureSession(defaultCols, defaultRows)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Shutdown)
	cc := attachTest(t, s, ms, "")
	pane := ms.paneFor("app")
	return cc, func(out string) { _, _ = pane.Term.Write([]byte(out)) }
}

func wheel(cc *ClientConn, up bool, n int) {
	for range n {
		cc.ms.WithLock(func() { cc.handleMouseWheel(MouseWheelMsg{Up: up, Lines: 3}) })
	}
}

func TestWheelScrollsHistory(t *testing.T) {
	cc, write := scrollTest(t)
	for i := 1; i <= 100; i++ {
		write(fmt.Sprintf("out %d\r\n", i))
	}
	// a TUI redrawing its bottom lines adds nothing to scroll through
	for i := range 50 {
		write(fmt.Sprintf("\x1b[2K* working %d\r", i))
	}
	write("\x1b[2K") // done: the spinner line is cleared

	wheel(cc, true, 2) // 6 lines up
	frame := frameOf(cc)
	if !strings.Contains(frame, "SCROLLBACK") || strings.Contains(frame, "working 49") {
		t.Fatalf("not scrolled:\n%s", frame)
	}
	if strings.Contains(frame, "working") {
		t.Fatalf("redraw frames in the history:\n%s", frame)
	}
	first := strings.SplitN(frame, "\n", 2)[0]

	// new output keeps the view on the same lines
	for i := 101; i <= 120; i++ {
		write(fmt.Sprintf("out %d\r\n", i))
	}
	if got := strings.SplitN(frameOf(cc), "\n", 2)[0]; got != first {
		t.Fatalf("view moved with new output: %q, was %q", got, first)
	}

	wheel(cc, true, 1000) // the top: the first line of output
	if frame := frameOf(cc); !strings.HasPrefix(frame, "out 1 ") {
		t.Fatalf("top of history:\n%s", frame)
	}
	wheel(cc, false, 1000) // back to live
	if cc.scrollMode || strings.Contains(frameOf(cc), "SCROLLBACK") {
		t.Fatal("still scrolled at the bottom")
	}
}

// With nothing scrolled off, there is nothing to scroll to.
func TestWheelNoHistory(t *testing.T) {
	cc, write := scrollTest(t)
	write("just one line\r\n")
	wheel(cc, true, 3)
	if cc.scrollMode {
		t.Fatal("scroll mode with nothing to scroll")
	}
}

// Programs that asked for the mouse, or use the alternate screen, get the
// wheel; sax does not scroll over them.
func TestWheelGoesToApp(t *testing.T) {
	cc, write := scrollTest(t)
	for i := range 100 {
		write(fmt.Sprintf("out %d\r\n", i))
	}
	write("\x1b[?1049h") // full-screen program
	wheel(cc, true, 3)
	if cc.scrollMode {
		t.Fatal("sax scrolled over a full-screen program")
	}
	write("\x1b[?1049l")
	wheel(cc, true, 1)
	if !cc.scrollMode {
		t.Fatal("no scroll after the program left the alternate screen")
	}
}

// A scroll belongs to one pane: when the client's pane changes (another
// client or a tool switches the tab), it ends instead of applying the old
// pane's offset to the new one.
func TestScrollEndsOnPaneSwitch(t *testing.T) {
	s := NewServer("scroll-switch")
	s.InitTabs = []TabSpec{{Name: "a", Cmd: []string{"sleep", "60"}}, {Name: "b", Cmd: []string{"sleep", "60"}}}
	ms, err := s.ensureSession(defaultCols, defaultRows)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Shutdown)
	cc := attachTest(t, s, ms, "")
	a, b := ms.paneFor("a"), ms.paneFor("b")
	for i := range 20000 {
		fmt.Fprintf(a.Term, "a %d\r\n", i)
	}
	for i := range 50 {
		fmt.Fprintf(b.Term, "b %d\r\n", i)
	}
	ms.WithLock(func() { ms.Session.GoToTab(0) })
	wheel(cc, true, 5)
	if !cc.scrollMode {
		t.Fatal("not scrolled")
	}
	ms.WithLock(func() { ms.Session.GoToTab(1) })
	if frame := frameOf(cc); strings.Contains(frame, "SCROLLBACK") || cc.scrollMode {
		t.Fatalf("still scrolled after the switch:\n%s", frame)
	}
	wheel(cc, false, 1)
	wheel(cc, true, 1)
	if !strings.Contains(frameOf(cc), "b ") {
		t.Fatal("scroll on the new pane")
	}
}

// A program with mouse reporting gets the wheel through handleMouseWheel.
func TestWheelMouseReporting(t *testing.T) {
	cc, write := scrollTest(t)
	for i := range 100 {
		write(fmt.Sprintf("out %d\r\n", i))
	}
	write("\x1b[?1000h\x1b[?1006h")
	wheel(cc, true, 2)
	if cc.scrollMode {
		t.Fatal("sax scrolled over a program that asked for the mouse")
	}
}
