package terminal

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/asc/sax/internal/scrollback"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/vt"
)

// emuScrollback is how many scrolled-off lines the emulator holds between
// two drains into History: more than one PTY read (32 KiB) can scroll.
const emuScrollback = 1 << 16

// ed3 is "erase scrollback": a terminal drops its history on it.
var ed3 = []byte("\x1b[3J")

// Terminal wraps a vt.SafeEmulator providing thread-safe terminal emulation.
type Terminal struct {
	emu  *vt.SafeEmulator
	mu   sync.RWMutex
	cols int
	rows int

	// Scrollback is the pane's output as lines, assembled from the raw
	// byte stream: what `sax logs` follows. It is not what the screen
	// showed: a TUI's in-place redraws end up in it.
	Scrollback *scrollback.Buffer

	// History holds the lines that scrolled off the top of the screen, as
	// in tmux or iTerm: what the mouse wheel and copy mode show above the
	// screen.
	History *scrollback.Buffer

	// cursorHidden mirrors DECTCEM (CSI ?25 l/h). TUIs that draw their own
	// cursor hide the real one; sax must not paint a second one over theirs.
	cursorHidden atomic.Bool

	modesMu sync.Mutex
	mouse   map[ansi.Mode]bool // mouse reporting modes the program enabled

	tail []byte // the end of the last write, to catch an ESC[3J split across reads
}

// mouseModes are the DEC modes that make a terminal report mouse events.
var mouseModes = []ansi.Mode{
	ansi.ModeMouseX10, ansi.ModeMouseNormal, ansi.ModeMouseHighlight,
	ansi.ModeMouseButtonEvent, ansi.ModeMouseAnyEvent,
}

// New creates a new Terminal with the given dimensions.
func New(cols, rows int) *Terminal {
	emu := vt.NewSafeEmulator(cols, rows)
	emu.SetScrollbackSize(emuScrollback)
	t := &Terminal{
		emu:        emu,
		cols:       cols,
		rows:       rows,
		Scrollback: scrollback.NewBuffer(scrollback.ConfiguredCapacity()),
		History:    scrollback.NewBuffer(scrollback.ConfiguredCapacity()),
		mouse:      map[ansi.Mode]bool{},
	}
	emu.SetCallbacks(vt.Callbacks{
		CursorVisibility: func(visible bool) { t.cursorHidden.Store(!visible) },
		EnableMode:       func(m ansi.Mode) { t.setMouseMode(m, true) },
		DisableMode:      func(m ansi.Mode) { t.setMouseMode(m, false) },
	})
	return t
}

func (t *Terminal) setMouseMode(m ansi.Mode, on bool) {
	for _, mm := range mouseModes {
		if m == mm {
			t.modesMu.Lock()
			t.mouse[m] = on
			t.modesMu.Unlock()
			return
		}
	}
}

func (t *Terminal) mouseReporting() bool {
	t.modesMu.Lock()
	defer t.modesMu.Unlock()
	for _, on := range t.mouse {
		if on {
			return true
		}
	}
	return false
}

// Cursor returns the emulator's cursor cell (0-based) and whether the
// application wants it shown.
func (t *Terminal) Cursor() (x, y int, visible bool) {
	pos := t.emu.CursorPosition()
	return pos.X, pos.Y, !t.cursorHidden.Load()
}

// Write feeds raw bytes from the PTY into the terminal emulator, the
// Scrollback (raw lines) and the History (lines scrolled off the screen).
func (t *Terminal) Write(p []byte) (int, error) {
	t.Scrollback.AppendOutput(p)
	t.mu.Lock()
	defer t.mu.Unlock()
	n, err := t.emu.Write(p)
	if t.sawED3(p) {
		t.History.Clear()
	}
	t.drainLocked()
	return n, err
}

// sawED3 reports whether p, joined to the end of the previous write,
// contains ESC[3J. Caller holds t.mu.
func (t *Terminal) sawED3(p []byte) bool {
	joined := append(t.tail, p...)
	found := bytes.Contains(joined, ed3)
	keep := min(len(joined), len(ed3)-1)
	t.tail = append(t.tail[:0], joined[len(joined)-keep:]...)
	return found
}

// drainLocked moves the lines the emulator scrolled off into History.
// Caller holds t.mu.
func (t *Terminal) drainLocked() {
	sb := t.emu.Scrollback()
	if sb == nil || sb.Len() == 0 {
		return
	}
	for _, line := range sb.Lines() {
		t.History.AppendLine(line.Render())
	}
	t.emu.ClearScrollback()
}

// Read returns terminal responses the emulator generates in reply to
// application queries (Device Attributes `ESC[c`, cursor-position reports,
// XTVERSION, in-band resize, etc.) and input sent with SendMouse/SendKey.
// These MUST be forwarded back to the PTY: the emulator writes them to an
// internal unbuffered pipe, so if nothing drains this Read the first query a
// TUI sends (e.g. Claude at startup) blocks Write forever and stalls all
// output — the pane renders blank.
func (t *Terminal) Read(p []byte) (int, error) {
	return t.emu.Read(p)
}

// Render returns the ANSI-encoded string representation of the terminal screen.
func (t *Terminal) Render() string {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.emu.Render()
}

// ScreenLines returns the screen's rows, styled, top to bottom.
func (t *Terminal) ScreenLines() []string {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.screenLocked()
}

func (t *Terminal) screenLocked() []string {
	return strings.Split(strings.ReplaceAll(t.emu.Render(), "\r\n", "\n"), "\n")
}

// View returns what a terminal lets you scroll through: the history, then
// the screen without the blank rows below the output, and the history's
// serial (TotalWritten) at that moment, all read under one lock so no line
// is missed or doubled between them.
func (t *Terminal) View() ([]string, int64) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	screen := t.screenLocked()
	end := len(screen)
	for end > 0 && strings.TrimSpace(ansi.Strip(screen[end-1])) == "" {
		end--
	}
	return append(t.History.AllLines(), screen[:end]...), t.History.TotalWritten()
}

// WheelToApp hands a mouse-wheel step to the program when it wants it, as
// a terminal does: as wheel events when it enabled mouse reporting, as
// arrow keys (one per line) on the alternate screen (less, man, vim).
// It reports false when the wheel should scroll sax's own history.
func (t *Terminal) WheelToApp(up bool, lines int) bool {
	if t.mouseReporting() {
		btn := vt.MouseWheelDown
		if up {
			btn = vt.MouseWheelUp
		}
		x, y := t.Cols()/2, t.Rows()/2
		t.emu.SendMouse(vt.MouseWheel{X: x, Y: y, Button: btn})
		return true
	}
	if !t.emu.IsAltScreen() {
		return false
	}
	key := uv.KeyPressEvent{Code: uv.KeyDown}
	if up {
		key.Code = uv.KeyUp
	}
	for range max(lines, 1) {
		t.emu.SendKey(key)
	}
	return true
}

// Resize updates the terminal dimensions.
func (t *Terminal) Resize(cols, rows int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	// Shrinking cuts rows off the bottom, where the newest output is. As
	// tmux does, scroll the top rows into the history first so the cursor
	// row stays on screen.
	if y := t.emu.CursorPosition().Y; rows > 0 && y >= rows && !t.emu.IsAltScreen() {
		n := y - rows + 1
		_, _ = t.emu.Write([]byte(fmt.Sprintf("\x1b[%dS\x1b[%dA", n, n)))
	}
	t.cols = cols
	t.rows = rows
	t.emu.Resize(cols, rows)
	t.drainLocked()
}

// Cols returns the current column count.
func (t *Terminal) Cols() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.cols
}

// Rows returns the current row count.
func (t *Terminal) Rows() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.rows
}
