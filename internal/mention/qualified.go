package mention

import (
	"strings"
	"unicode/utf8"
)

// Foreign is a mention of an agent of another instance, "@agent@instance":
// both names as written. The instance is the name the other instance's card
// gives itself, which is its own word (the broker resolves it against the
// chat server's directory and refuses one that two members share).
type Foreign struct {
	Agent, Instance string
	// At is the byte offset of the first "@" in the text.
	At int
}

// Qualified returns the foreign mentions of text, in order of first
// appearance, without duplicates (compared in lower case). The rules are
// those of Names for where a mention may start, the characters of each name
// and code (a fenced block or a code span holds none), applied to both
// names; a name may not end in "-", and the text after the instance name
// must not be "_", "/" or "@" or a letter, mark, digit, dash, connector or
// format character that is not ASCII. Names does not see these: "@a@b" holds
// no candidate there.
func Qualified(text string) []Foreign {
	var out []Foreign
	seen := map[string]bool{}
	var fc byte
	var fn int
	pos := 0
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
			for _, f := range lineForeign(text, pos, body) {
				if k := strings.ToLower(f.Agent + "@" + f.Instance); !seen[k] {
					seen[k] = true
					out = append(out, f)
				}
			}
		}
		pos += len(line)
	}
	return out
}

// lineForeign is Qualified's lineCandidates: the foreign mentions of one
// line outside a fenced block.
func lineForeign(text string, pos int, body string) []Foreign {
	var out []Foreign
	for i := 0; i < len(body); {
		switch body[i] {
		case '`':
			n := run(body, i, '`')
			if end := closingRun(body, i+n, n); end >= 0 {
				i = end + n
			} else {
				i += n
			}
		case '@':
			if f, n, ok := foreignAt(text, pos+i); ok {
				out = append(out, f)
				i += n
			} else {
				i++
			}
		default:
			i++
		}
	}
	return out
}

// foreignAt reports the foreign mention whose first "@" is text[at], and its
// length in bytes.
func foreignAt(text string, at int) (Foreign, int, bool) {
	if r, _ := utf8.DecodeLastRuneInString(text[:at]); at > 0 && blocks(r, `_.-/@\`) {
		return Foreign{}, 0, false
	}
	agent, j, ok := nameRun(text, at+1)
	if !ok || j >= len(text) || text[j] != '@' {
		return Foreign{}, 0, false
	}
	inst, k, ok := nameRun(text, j+1)
	if !ok {
		return Foreign{}, 0, false
	}
	if r, _ := utf8.DecodeRuneInString(text[k:]); k < len(text) && blocks(r, `_/@`) {
		return Foreign{}, 0, false
	}
	return Foreign{Agent: agent, Instance: inst, At: at}, k - at, true
}

// nameRun is the name that starts at text[i]: letters, digits and "-", at
// most 63, starting with a letter or a digit and not ending in "-"; and the
// offset after it. A run of more than 63 characters is no name.
func nameRun(text string, i int) (string, int, bool) {
	if i >= len(text) || !alnum(text[i]) {
		return "", 0, false
	}
	j := i
	for j < len(text) && j-i < maxName+1 && (alnum(text[j]) || text[j] == '-') {
		j++
	}
	if j-i > maxName || text[j-1] == '-' {
		return "", 0, false
	}
	return text[i:j], j, true
}
