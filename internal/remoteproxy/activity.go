package remoteproxy

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// The cleaner of an agent's pane text. The pane holds whatever the agent
// printed; before any of it reaches the page it is cleaned here (escape
// sequences, control and bidi characters gone) and bounded in lines and
// bytes, and the page writes it as text only. The live output stream
// (live.go) runs it on every capture.

const (
	// The cleaned answer keeps at most this many of the last lines, each cut
	// to activityLineRunes, and at most activityMaxBytes in all (plan 4.3).
	activityMaxLines  = 80
	activityLineRunes = 400
	activityMaxBytes  = 16 << 10
	// activityEscapeRunes bounds one escape sequence.
	activityEscapeRunes = 64
	// activityMaxCapture bounds the capture: a wide pane times the rows is
	// far below it, and anything above is refused, not cut.
	activityMaxCapture = 1 << 20
)

// cleanActivity reduces captured pane text to printable lines: escape
// sequences (CSI, OSC, DCS and the rest, 7- and 8-bit) and every other
// control character go, as do format characters (bidi, zero-width, tags) and
// line separators, which could make one line read as another. A tab stays.
// Then the trailing blanks of each line and the blank lines at the ends go,
// and the last lines that fit the limits are kept. The bool reports a line
// cut or lines dropped by the byte cap; dropping the lines before the last
// activityMaxLines does not set it, as a long pane always has them.
//
// tmux stores a C1 introducer the agent prints as a plain cell and writes it
// back out, so a sequence never outlives its line or activityEscapeRunes: an
// unterminated one would otherwise hide every later line.
func cleanActivity(s string) (string, bool) {
	var b strings.Builder
	b.Grow(min(len(s), activityMaxCapture))
	const (
		text = iota
		escape
		csi
		str     // OSC, DCS, SOS, PM, APC: up to BEL or ST
		strEsc  // ESC inside a string
		escTail // intermediates of a two-character sequence
	)
	state, seq := text, 0
	for _, c := range s {
		if state != text {
			seq++
			if c == '\n' || seq > activityEscapeRunes {
				state = text
			}
		}
		switch state {
		case escape:
			switch {
			case c == '[':
				state = csi
			case c == ']' || c == 'P' || c == 'X' || c == '^' || c == '_':
				state = str
			case c >= 0x20 && c <= 0x2f:
				state = escTail
			default:
				state = text
			}
			continue
		case escTail:
			if c < 0x20 || c > 0x2f {
				state = text
			}
			continue
		case csi:
			if c >= 0x40 && c <= 0x7e || c > 0x7e {
				state = text
			}
			continue
		case str:
			switch c {
			case 0x07, 0x9c:
				state = text
			case 0x1b:
				state = strEsc
			}
			continue
		case strEsc:
			state = str
			if c == '\\' {
				state = text
			}
			continue
		}
		switch {
		case c == 0x1b:
			state, seq = escape, 0
		case c == 0x9b:
			state, seq = csi, 0
		case c == 0x90 || c == 0x9d || c == 0x98 || c == 0x9e || c == 0x9f:
			state, seq = str, 0
		case c == '\n' || c == '\t':
			b.WriteRune(c)
		case c < 0x20 || c >= 0x7f && c <= 0x9f:
		case c == 0x2028 || c == 0x2029 || unicode.Is(unicode.Cf, c):
		default:
			b.WriteRune(c)
		}
	}
	lines := strings.Split(b.String(), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for len(lines) > 0 && lines[0] == "" {
		lines = lines[1:]
	}
	truncated := false
	if len(lines) > activityMaxLines {
		lines = lines[len(lines)-activityMaxLines:]
	}
	for i, l := range lines {
		if utf8.RuneCountInString(l) > activityLineRunes {
			lines[i], truncated = string([]rune(l)[:activityLineRunes])+"…", true
		}
	}
	size := 0
	start := len(lines)
	for start > 0 && size+len(lines[start-1])+1 <= activityMaxBytes {
		size += len(lines[start-1]) + 1
		start--
	}
	if start > 0 {
		truncated = true
	}
	return strings.Join(lines[start:], "\n"), truncated
}
