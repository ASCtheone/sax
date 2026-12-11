package server

import (
	"fmt"
	"strings"

	"github.com/asc/sax/internal/scrollback"
	"github.com/asc/sax/internal/terminal"
)

// viewSnapshot copies viewLines into a buffer for copy mode, which
// navigates a frozen view.
func viewSnapshot(t *terminal.Terminal) *scrollback.Buffer {
	lines, _ := t.View()
	b := scrollback.NewBuffer(max(len(lines), 1))
	for _, l := range lines {
		b.AppendLine(l)
	}
	return b
}

// scrollView returns the pane's view and keeps a scrolled view on the same
// lines while output arrives (lines that scroll into the history push the
// view's bottom up). A scroll belongs to one pane: when the client's pane
// changed (tab switch, pane closed), it ends. The offset is kept within
// [0, len(view) - rows].
func (cc *ClientConn) scrollView(paneID string, t *terminal.Terminal, rows int) []string {
	all, serial := t.View()
	if cc.scrollMode && cc.scrollPane == paneID {
		cc.scrollOffset += int(serial - cc.scrollAnchor)
	} else {
		cc.scrollMode, cc.scrollOffset = false, 0
	}
	cc.scrollPane, cc.scrollAnchor = paneID, serial
	cc.scrollOffset = max(0, min(cc.scrollOffset, len(all)-rows))
	if cc.scrollOffset == 0 {
		cc.scrollMode = false
	}
	return all
}

// handleMouseWheel scrolls the history, or hands the wheel to the program
// in the pane when it asked for it (mouse reporting, alternate screen).
func (cc *ClientConn) handleMouseWheel(msg MouseWheelMsg) {
	pane := cc.pane()
	if pane == nil {
		return
	}
	lines := msg.Lines
	if lines <= 0 {
		lines = 3
	}
	if !cc.scrollMode && pane.Term.WheelToApp(msg.Up, lines) {
		return
	}

	_, h := cc.Size()
	wasScrolled := cc.scrollMode
	cc.scrollView(pane.ID, pane.Term, h-1)
	if wasScrolled && !cc.scrollMode && !msg.Up {
		cc.MarkDirty()
		return
	}
	if msg.Up {
		cc.scrollOffset += lines
	} else {
		cc.scrollOffset -= lines
	}
	cc.scrollMode = true
	cc.scrollView(pane.ID, pane.Term, h-1)
	cc.MarkDirty()
}

// renderScrollback renders the scrolled view: history and screen lines
// with an indicator bar, or "" when the scroll ended (the pane changed, or
// the view is back at the bottom). Lines are ANSI-aware, so it truncates
// and pads on visible columns.
func (cc *ClientConn) renderScrollback(w, h int) string {
	pane := cc.pane()
	if pane == nil {
		return ""
	}
	viewH := h - 1 // the indicator bar
	all := cc.scrollView(pane.ID, pane.Term, viewH)
	if !cc.scrollMode {
		return ""
	}
	total := len(all)

	end := total - cc.scrollOffset
	start := max(0, end-viewH)
	rows := make([]string, 0, viewH+1)
	for _, l := range all[start:end] {
		rows = append(rows, padLineToVisibleWidth(l, w))
	}
	for len(rows) < viewH {
		rows = append(rows, strings.Repeat(" ", w))
	}

	pct := 100
	if total > 0 {
		pct = end * 100 / total
	}
	indicator := fmt.Sprintf(" [SCROLLBACK: line %d/%d (%d%%)] wheel to scroll | any key to exit ", end, total, pct)
	rows = append(rows, "\x1b[30;43m"+padLineToVisibleWidth(indicator, w)+"\x1b[0m")
	return strings.Join(rows, "\n")
}
