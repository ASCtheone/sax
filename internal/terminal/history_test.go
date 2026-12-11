package terminal

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

func plain(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = strings.TrimRight(ansi.Strip(l), " ")
	}
	return out
}

// Lines that scroll off the top of the screen go to the history, as in
// tmux or iTerm; the screen itself is not part of it.
func TestHistoryKeepsScrolledOffLines(t *testing.T) {
	term := New(20, 5)
	for i := range 12 {
		fmt.Fprintf(term, "line %d\r\n", i)
	}
	h := plain(term.History.AllLines())
	if len(h) != 8 || h[0] != "line 0" || h[7] != "line 7" {
		t.Fatalf("history = %q", h)
	}
	if s := plain(term.ScreenLines()); s[0] != "line 8" || s[3] != "line 11" {
		t.Fatalf("screen = %q", s)
	}
}

// A TUI that redraws its bottom area in place (Claude's prompt box and
// spinner: cursor up, erase line, rewrite) must not fill the history with
// copies of each frame.
func TestHistoryIgnoresInPlaceRedraws(t *testing.T) {
	term := New(30, 6)
	fmt.Fprint(term, "answer one\r\nanswer two\r\n")
	for i := range 200 {
		fmt.Fprintf(term, "\x1b[2K> prompt\r\n\x1b[2K* thinking %d\x1b[1A\r", i)
	}
	if n := term.History.LineCount(); n != 0 {
		t.Fatalf("history has %d lines: %q", n, plain(term.History.AllLines()))
	}
	if s := plain(term.ScreenLines()); s[0] != "answer one" || s[3] != "* thinking 199" {
		t.Fatalf("screen = %q", s)
	}
}

// ESC[3J clears a terminal's scrollback; programs send it with a full
// redraw, and keeping the old copy would show everything twice.
func TestHistoryClearedByED3(t *testing.T) {
	term := New(20, 3)
	for i := range 10 {
		fmt.Fprintf(term, "old %d\r\n", i)
	}
	before := term.History.TotalWritten()
	fmt.Fprint(term, "\x1b[2J\x1b[3J\x1b[Hnew\r\n")
	if n := term.History.LineCount(); n != 0 {
		t.Fatalf("history after ED3 = %q", plain(term.History.AllLines()))
	}
	if term.History.TotalWritten() < before {
		t.Fatal("serials must stay monotonic")
	}
}

func TestHistoryKeepsColours(t *testing.T) {
	term := New(20, 2)
	fmt.Fprint(term, "\x1b[31mred\x1b[0m\r\n\r\n\r\n")
	h := term.History.AllLines()
	if len(h) == 0 || !strings.Contains(h[0], "31") || ansi.Strip(h[0]) != "red" {
		t.Fatalf("history = %q", h)
	}
}

// readInput collects what the terminal sends to the program.
func readInput(t *testing.T, term *Terminal) <-chan []byte {
	t.Helper()
	ch := make(chan []byte, 16)
	go func() {
		buf := make([]byte, 256)
		for {
			n, err := term.Read(buf)
			if err != nil {
				return
			}
			ch <- bytes.Clone(buf[:n])
		}
	}()
	return ch
}

func next(t *testing.T, ch <-chan []byte) string {
	t.Helper()
	select {
	case b := <-ch:
		return string(b)
	case <-time.After(2 * time.Second):
		t.Fatal("nothing sent to the program")
		return ""
	}
}

func TestWheelToApp(t *testing.T) {
	t.Run("plain shell keeps the wheel", func(t *testing.T) {
		term := New(20, 5)
		if term.WheelToApp(true, 2) {
			t.Fatal("wheel sent to a program that did not ask for it")
		}
	})
	t.Run("mouse reporting gets wheel events", func(t *testing.T) {
		term := New(20, 5)
		in := readInput(t, term)
		fmt.Fprint(term, "\x1b[?1000h\x1b[?1006h")
		if !term.WheelToApp(true, 1) {
			t.Fatal("not sent")
		}
		if got := next(t, in); !strings.HasPrefix(got, "\x1b[<64;") {
			t.Fatalf("sent %q", got)
		}
		fmt.Fprint(term, "\x1b[?1000l")
		if term.WheelToApp(false, 1) {
			t.Fatal("sent after mouse reporting was turned off")
		}
	})
	t.Run("alternate screen gets arrow keys", func(t *testing.T) {
		term := New(20, 5)
		in := readInput(t, term)
		fmt.Fprint(term, "\x1b[?1049h")
		if !term.WheelToApp(false, 2) {
			t.Fatal("not sent")
		}
		if got := next(t, in) + next(t, in); got != "\x1b[B\x1b[B" {
			t.Fatalf("sent %q", got)
		}
	})
}

// Shrinking the pane keeps the newest lines on screen and the cut ones in
// the history, as tmux does.
func TestResizeShrinkKeepsNewestLines(t *testing.T) {
	term := New(20, 10)
	for i := range 10 {
		fmt.Fprintf(term, "line %d", i)
		if i < 9 {
			fmt.Fprint(term, "\r\n")
		}
	}
	term.Resize(20, 4)
	h, s := plain(term.History.AllLines()), plain(term.ScreenLines())
	if len(h) != 6 || h[0] != "line 0" || h[5] != "line 5" || s[0] != "line 6" || s[3] != "line 9" {
		t.Fatalf("history %q screen %q", h, s)
	}
}

func TestHistoryClearedBySplitED3(t *testing.T) {
	term := New(20, 3)
	for i := range 10 {
		fmt.Fprintf(term, "old %d\r\n", i)
	}
	fmt.Fprint(term, "\x1b[2J\x1b[")
	fmt.Fprint(term, "3J\x1b[Hnew\r\n")
	if n := term.History.LineCount(); n != 0 {
		t.Fatalf("history after split ED3 = %q", plain(term.History.AllLines()))
	}
}

// Claude's case: a full screen of output with a prompt box at the bottom
// redrawn in place.
func TestHistoryBottomRedrawFullScreen(t *testing.T) {
	term := New(30, 6)
	for i := range 20 {
		fmt.Fprintf(term, "answer %d\r\n", i)
	}
	fmt.Fprint(term, "> prompt\r\n* thinking")
	before := term.History.LineCount()
	for i := range 200 {
		fmt.Fprintf(term, "\r\x1b[2K\x1b[1A\r\x1b[2K> prompt\r\n* thinking %d", i)
	}
	if n := term.History.LineCount(); n != before {
		t.Fatalf("redraws added %d lines to the history", n-before)
	}
	all, _ := term.View()
	if got := plain(all); got[len(got)-1] != "* thinking 199" || got[0] != "answer 0" {
		t.Fatalf("view = %q", got)
	}
}
