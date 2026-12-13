// Package mention finds the candidate names in a chat message's text. It is
// pure: no I/O and no knowledge of rooms. rooms.Table.Address decides which
// candidates are mentions, against the members of one room.
//
// The rules, in full:
//
//  1. A mention can start only at an ASCII "@" (U+0040) that is the first
//     character of the text, or that follows a character other than an
//     ASCII letter, a digit, "_", ".", "-", "/", "@" or "\". So
//     alice@example.com holds no mention, and "\@name" is never one.
//  2. The name is the longest run after the "@" of at most 63 ASCII
//     letters, digits and "-", starting with a letter or a digit, with any
//     trailing "-" left out. (A longer run is then followed by a letter or
//     a digit, which rule 3 refuses.)
//  3. The name must be followed by the end of the text or by a character
//     other than an ASCII letter, a digit, "_", "/" or "@". So @types/node,
//     @ci/cd and @a@b hold no candidate.
//  4. Code holds no mention: text inside a fenced block (from a line that
//     starts with three backticks to the next such line, or the end of the
//     text), and text between a run of backticks and the next run of the
//     same length on the same line. An unclosed run reaches the end of its
//     line.
//  5. The same name twice (compared in lower case) is one candidate.
package mention

import (
	"strings"
	"unicode"
)

// maxName is the longest name: config's name rule allows 63 characters.
const maxName = 63

// Names returns the candidate names of text, in order of first appearance,
// each as written the first time it appears, without duplicates (compared in
// lower case). first is the candidate the text starts with, after leading
// white space, as written; "" when the text does not start with one.
func Names(text string) (names []string, first string) {
	seen := map[string]bool{}
	firstPos := leadingSpace(text)
	inFence := false
	pos := 0 // byte offset of the current line in text
	for line := range strings.SplitAfterSeq(text, "\n") {
		body := strings.TrimSuffix(line, "\n")
		if strings.HasPrefix(body, "```") {
			inFence = !inFence
			pos += len(line)
			continue
		}
		if !inFence {
			for _, c := range lineCandidates(text, pos, body) {
				if c.at == firstPos {
					first = c.name
				}
				if k := strings.ToLower(c.name); !seen[k] {
					seen[k] = true
					names = append(names, c.name)
				}
			}
		}
		pos += len(line)
	}
	return names, first
}

// candidate is a name and the byte offset of its "@" in the whole text.
type candidate struct {
	name string
	at   int
}

// lineCandidates finds the candidates of one line outside a fenced block.
// text and pos are the whole text and the line's offset in it, so the rule
// on the character before an "@" can look back past the line's start.
func lineCandidates(text string, pos int, body string) []candidate {
	var out []candidate
	for i := 0; i < len(body); {
		switch body[i] {
		case '`':
			n := run(body, i, '`')
			end := closingRun(body, i+n, n)
			if end < 0 {
				return out // an unclosed run reaches the end of the line
			}
			i = end + n
		case '@':
			if name, ok := candidateAt(text, pos+i); ok {
				out = append(out, candidate{name: name, at: pos + i})
				i += 1 + len(name)
			} else {
				i++
			}
		default:
			i++
		}
	}
	return out
}

// run is the length of the run of c that starts at s[i].
func run(s string, i int, c byte) int {
	n := 0
	for i+n < len(s) && s[i+n] == c {
		n++
	}
	return n
}

// closingRun is the offset of the next run of exactly n backticks at or
// after i, or -1.
func closingRun(s string, i, n int) int {
	for i < len(s) {
		if s[i] != '`' {
			i++
			continue
		}
		m := run(s, i, '`')
		if m == n {
			return i
		}
		i += m
	}
	return -1
}

// candidateAt reports the name of the candidate whose "@" is text[at].
func candidateAt(text string, at int) (string, bool) {
	if at > 0 && blocksStart(lastRune(text[:at])) {
		return "", false
	}
	j := at + 1
	if j >= len(text) || !alnum(text[j]) {
		return "", false
	}
	for j < len(text) && j-at-1 < maxName && (alnum(text[j]) || text[j] == '-') {
		j++
	}
	name := strings.TrimRight(text[at+1:j], "-")
	if end := at + 1 + len(name); end < len(text) && blocksEnd(text[end]) {
		return "", false
	}
	return name, true
}

// lastRune is the last rune of a non-empty s; an invalid byte is U+FFFD,
// which allows a start like any other character outside the list.
func lastRune(s string) rune {
	r := []rune(s[max(0, len(s)-4):])
	return r[len(r)-1]
}

func alnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// blocksStart: the characters that may not come before a mention's "@".
func blocksStart(r rune) bool {
	return r < 0x80 && (alnum(byte(r)) || strings.ContainsRune(`_.-/@\`, r))
}

// blocksEnd: the characters that may not follow a mention's name. A letter,
// a digit or "-" cannot follow it except after a trailing "-" was left out,
// and "-" is allowed there.
func blocksEnd(c byte) bool {
	return alnum(c) || c == '_' || c == '/' || c == '@'
}

// leadingSpace is the offset of the first character that is not white
// space.
func leadingSpace(s string) int {
	return len(s) - len(strings.TrimLeftFunc(s, unicode.IsSpace))
}
