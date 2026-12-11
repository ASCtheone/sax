package mcp

import "strings"

// decodeKeys turns sax_send text into the bytes a keyboard would send.
// Enter is a carriage return, as real terminals send it: \n (and a real
// newline in the text) become CR, so programs that read raw keys, such as
// a sax client in the pane over ssh, see Enter rather than Ctrl-J.
// Escapes: \n \r \t, \e (Escape), \xNN (any byte: \x03 Ctrl-C, \x15
// Ctrl-U) and \\ (a backslash). Unknown or incomplete escapes are kept.
func decodeKeys(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); i++ {
		c := text[i]
		if c == '\n' {
			b.WriteByte('\r')
			continue
		}
		if c != '\\' || i+1 == len(text) {
			b.WriteByte(c)
			continue
		}
		switch next := text[i+1]; next {
		case 'n', 'r':
			b.WriteByte('\r')
			i++
		case 't':
			b.WriteByte('\t')
			i++
		case 'e':
			b.WriteByte(0x1b)
			i++
		case '\\':
			b.WriteByte('\\')
			i++
		case 'x':
			if v, ok := hexByte(text, i+2); ok {
				b.WriteByte(v)
				i += 3
			} else {
				b.WriteByte(c)
			}
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// hexByte reads two hex digits at text[i:].
func hexByte(text string, i int) (byte, bool) {
	if i+2 > len(text) {
		return 0, false
	}
	var v byte
	for _, d := range []byte(text[i : i+2]) {
		switch {
		case d >= '0' && d <= '9':
			v = v<<4 | (d - '0')
		case d >= 'a' && d <= 'f':
			v = v<<4 | (d - 'a' + 10)
		case d >= 'A' && d <= 'F':
			v = v<<4 | (d - 'A' + 10)
		default:
			return 0, false
		}
	}
	return v, true
}
