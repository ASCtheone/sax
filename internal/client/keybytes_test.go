package client

import (
	"bytes"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// Keys a nested program needs: Enter is CR; Ctrl-J is LF, which sax_send
// and pasted text deliver; Ctrl-\ is SIGQUIT.
func TestKeyToBytes(t *testing.T) {
	for _, c := range []struct {
		key  tea.KeyType
		want []byte
	}{
		{tea.KeyEnter, []byte{'\r'}},
		{tea.KeyCtrlJ, []byte{'\n'}},
		{tea.KeyCtrlQ, []byte{17}},
		{tea.KeyCtrlBackslash, []byte{28}},
		{tea.KeyCtrlCloseBracket, []byte{29}},
		{tea.KeyCtrlCaret, []byte{30}},
		{tea.KeyCtrlUnderscore, []byte{31}},
		{tea.KeyCtrlU, []byte{21}},
	} {
		if got := keyToBytes(tea.KeyMsg{Type: c.key}); !bytes.Equal(got, c.want) {
			t.Errorf("%v = %v, want %v", c.key, got, c.want)
		}
	}
}
