// Package mention finds the candidate names in a chat message's text. It is
// pure: no I/O and no knowledge of rooms. The rooms package's Address
// decides which candidates are mentions, against the members of one room.
//
// The rules, in full:
//
//  1. A mention can start only at an ASCII "@" (U+0040) that is the first
//     character of the text, or that follows a character other than an
//     ASCII letter, a digit, "_", ".", "-", "/", "@" or "\", or a non-ASCII
//     letter, mark, digit, dash (Pd), connector (Pc) or format character
//     (Cf, such as U+200C and U+200D). So alice@example.com and
//     josé@example.com hold no mention, and "\@name" is never one.
//  2. The name is the longest run after the "@" of at most 63 ASCII
//     letters, digits and "-", starting with a letter or a digit, with any
//     trailing "-" left out.
//  3. The run, trailing "-" included, must be followed by the end of the
//     text or by a character other than an ASCII letter, a digit, "_", "/"
//     or "@", and other than a non-ASCII letter, mark, digit, Pd, Pc or Cf.
//     So @types/node, @ci/cd, @ci-/cd, @a@b, a lookalike letter
//     (@ci-fixеr with a Cyrillic "е") and a hidden joiner hold no
//     candidate. A run of more than 63 characters is followed by a letter,
//     a digit or "-": the first two refuse it.
//  4. Code holds no mention: text inside a fenced block, and text in a code
//     span. A fence is a line that starts with three or more backticks or
//     three or more tildes (a backtick fence line holds no other
//     backtick); the block ends at a line that starts with a run of the
//     same character at least as long, followed only by spaces and tabs,
//     or at the end of the text. A code span is a run of backticks
//     and the next run of the same length on the same line; a run with no
//     such partner is plain text. A backslash does not escape a backtick.
//  5. The same name twice (compared in lower case) is one candidate.
//
// The first mention: when the text, after leading invisible characters
// (see Invisible), starts with "@" and, after any invisible characters, a
// letter or a digit, Names reports that token as first even when rules 1
// to 3 refuse it, so that a mistyped first mention is refused rather than
// sent to the whole room. A refused token is not a candidate, so it
// resolves (the rooms package's Address) only when the same name also appears
// later in the text as a valid mention: "\u200d@bob hi @bob" names bob.
package mention

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxName is the longest name: config's name rule allows 63 characters.
const maxName = 63

// Names returns the candidate names of text, in order of first appearance,
// each as written the first time it appears, without duplicates (compared in
// lower case).
//
// first is what the text starts with, after leading invisible characters,
// when that is "@" and (after any invisible characters) a letter or a
// digit: the candidate there as written, or, if rules 1 to 3 refuse one
// there, the raw token (the text after the "@" up to the next white space,
// at most 64 characters). A raw token is in names only when the same name
// appears later as a valid mention; otherwise Address treats it as
// unknown. "" when the text does not start that way.
func Names(text string) (names []string, first string) {
	seen := map[string]bool{}
	firstPos := leadingSkip(text)
	var fc byte // the fence character, 0 outside a fenced block
	var fn int  // the opening fence's length
	pos := 0    // byte offset of the current line in text
	for line := range strings.SplitAfterSeq(text, "\n") {
		body := strings.TrimSuffix(line, "\n")
		switch {
		case fc != 0:
			if c, n := fenceRun(body); c == fc && n >= fn && strings.Trim(body[n:], " \t") == "" {
				fc = 0
			}
		default:
			if c, n := fenceRun(body); c != 0 {
				fc, fn = c, n
				break
			}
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
	if first == "" {
		first = rawFirst(text[firstPos:])
	}
	return names, first
}

// fenceRun is the fence character and the length of the run of it a line
// starts with, when the run is three or more backticks or tildes; 0, 0
// otherwise. As in CommonMark, a backtick run followed by a backtick
// later on the line is no fence ("```x``` @bob" is a code span, then a
// mention).
func fenceRun(body string) (byte, int) {
	if body == "" || (body[0] != '`' && body[0] != '~') {
		return 0, 0
	}
	n := run(body, 0, body[0])
	if n < 3 || body[0] == '`' && strings.Contains(body[n:], "`") {
		return 0, 0
	}
	return body[0], n
}

// rawFirst is the first token of s when s starts with "@" and, after any
// invisible characters other than white space, a letter or a digit: the text after the "@" up to
// the next white space, invisible characters included, at most 64
// characters. "" otherwise.
func rawFirst(s string) string {
	rest, ok := strings.CutPrefix(s, "@")
	if !ok {
		return ""
	}
	// White space ends the token, so only the other invisible characters
	// are skipped.
	hidden := func(r rune) bool { return Invisible(r) && !unicode.IsSpace(r) }
	if r, _ := utf8.DecodeRuneInString(strings.TrimLeftFunc(rest, hidden)); !unicode.IsLetter(r) && !unicode.IsDigit(r) {
		return ""
	}
	n := 0
	for i, r := range rest {
		if unicode.IsSpace(r) || n == maxName+1 {
			return rest[:i]
		}
		n++
	}
	return rest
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
			if end := closingRun(body, i+n, n); end >= 0 {
				i = end + n // a code span
			} else {
				i += n // no partner: plain text
			}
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
	if r, _ := utf8.DecodeLastRuneInString(text[:at]); at > 0 && blocks(r, `_.-/@\`) {
		return "", false
	}
	j := at + 1
	if j >= len(text) || !alnum(text[j]) {
		return "", false
	}
	for j < len(text) && j-at-1 < maxName && (alnum(text[j]) || text[j] == '-') {
		j++
	}
	// Rule 3 looks after the whole run, trailing "-" included, so @ci-/cd
	// is no mention of ci.
	if r, _ := utf8.DecodeRuneInString(text[j:]); j < len(text) && blocks(r, `_/@`) {
		return "", false
	}
	return strings.TrimRight(text[at+1:j], "-"), true
}

func alnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// blocks reports whether r may not stand next to a mention: an ASCII
// letter or digit, one of the ASCII characters in ascii, or a non-ASCII
// letter, mark, digit, dash, connector or format character, which could
// make the name look like another or hide a join. An invalid byte is
// U+FFFD, which does not block.
func blocks(r rune, ascii string) bool {
	if r < utf8.RuneSelf {
		return alnum(byte(r)) || strings.ContainsRune(ascii, r)
	}
	return unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsDigit(r) ||
		unicode.In(r, unicode.Pd, unicode.Pc, unicode.Cf)
}

// leadingSkip is the offset of the first character that is not invisible.
func leadingSkip(s string) int {
	return len(s) - len(strings.TrimLeftFunc(s, Invisible))
}

// Invisible reports whether r draws as nothing on its own, or only changes
// the character before it: white space, a format character (Cf, such as
// U+200D or U+FEFF), a nonspacing or enclosing mark (Mn, Me, such as
// U+FE0F), or a Unicode Default_Ignorable_Code_Point (such as U+034F or
// the Hangul filler U+3164, which is a letter). Leading invisible
// characters are skipped when looking for the first mention, and msgstore
// refuses a text that starts with one.
func Invisible(r rune) bool {
	return unicode.IsSpace(r) || unicode.In(r, unicode.Cf, unicode.Mn, unicode.Me, defaultIgnorable)
}

// defaultIgnorable is Default_Ignorable_Code_Point from the Unicode
// DerivedCoreProperties.txt (Unicode 16).
var defaultIgnorable = &unicode.RangeTable{
	R16: []unicode.Range16{
		{Lo: 0x00AD, Hi: 0x00AD, Stride: 1},
		{Lo: 0x034F, Hi: 0x034F, Stride: 1},
		{Lo: 0x061C, Hi: 0x061C, Stride: 1},
		{Lo: 0x115F, Hi: 0x1160, Stride: 1},
		{Lo: 0x17B4, Hi: 0x17B5, Stride: 1},
		{Lo: 0x180B, Hi: 0x180F, Stride: 1},
		{Lo: 0x200B, Hi: 0x200F, Stride: 1},
		{Lo: 0x202A, Hi: 0x202E, Stride: 1},
		{Lo: 0x2060, Hi: 0x206F, Stride: 1},
		{Lo: 0x3164, Hi: 0x3164, Stride: 1},
		{Lo: 0xFE00, Hi: 0xFE0F, Stride: 1},
		{Lo: 0xFEFF, Hi: 0xFEFF, Stride: 1},
		{Lo: 0xFFA0, Hi: 0xFFA0, Stride: 1},
		{Lo: 0xFFF0, Hi: 0xFFF8, Stride: 1},
	},
	R32: []unicode.Range32{
		{Lo: 0x1BCA0, Hi: 0x1BCA3, Stride: 1},
		{Lo: 0x1D173, Hi: 0x1D17A, Stride: 1},
		{Lo: 0xE0000, Hi: 0xE0FFF, Stride: 1},
	},
}
