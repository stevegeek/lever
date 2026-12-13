package mention

import (
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func TestNames(t *testing.T) {
	long := strings.Repeat("a", 63)
	for _, tc := range []struct {
		text  string
		names []string
		first string
	}{
		// Where a mention can start.
		{"@alice hi", []string{"alice"}, "alice"},
		{"hi @alice", []string{"alice"}, ""},
		{"hi\n@alice", []string{"alice"}, ""},
		{"(@alice)", []string{"alice"}, ""},
		{"alice@example.com", nil, ""},
		{"x_@a", nil, ""},
		{"x.@a", nil, ""},
		{"x-@a", nil, ""},
		{"x/@a", nil, ""},
		{"x@@a", nil, ""},
		{"9@a", nil, ""},
		{"é@a", nil, ""},                 // a non-ASCII letter blocks a start
		{"josé@example.com hi", nil, ""}, // S1
		{"\u0301@a", nil, "a"},           // a mark (invisible, so a raw first token)
		{"\u0663@a", nil, ""},            // a non-ASCII digit
		{"\u2011@a", nil, ""},            // a dash (Pd)
		{"\u203f@a", nil, ""},            // a connector (Pc)
		{"x\u200d@a", nil, ""},           // a format character (Cf)
		{"\u00bb@a", []string{"a"}, ""},  // other punctuation does not block
		{"\xff@a", []string{"a"}, ""},    // nor does an invalid byte
		{",@a", []string{"a"}, ""},
		{"@", nil, ""},
		{"@ alice", nil, ""},
		{"@-a", nil, ""},
		{"＠alice", nil, ""}, // only U+0040 starts a mention
		// What the name is.
		{"@ci-fixer, go", []string{"ci-fixer"}, "ci-fixer"},
		{"@ci-fixer- go", []string{"ci-fixer"}, "ci-fixer"},
		{"@ci-fixer--x", []string{"ci-fixer--x"}, "ci-fixer--x"},
		{"@Alice", []string{"Alice"}, "Alice"},
		{"@" + long, []string{long}, long},
		{"@" + long + "a", nil, long + "a"}, // too long: no candidate
		{"@" + long + "-", []string{long}, long},
		{"@" + long + "-x", []string{long}, long},       // 63 characters, then "-"
		{"@" + long[:62] + "-b", nil, long[:62] + "-b"}, // 64 characters,
		// What may follow the name.
		{"@alice.", []string{"alice"}, "alice"},
		{"@alice:", []string{"alice"}, "alice"},
		{"@alice!", []string{"alice"}, "alice"},
		{"@alice\n", []string{"alice"}, "alice"},
		{"@alice_x", nil, "alice_x"},
		{"@ci/cd is green", nil, "ci/cd"},
		{"see @types/node", nil, ""},
		{"@a@b", nil, "a@b"},
		{"@a.b", []string{"a"}, "a"},
		{"@aé", nil, "aé"},
		// S1: a non-ASCII letter, mark, digit, Pd, Pc or Cf after the name.
		{"@ci\u2011fixer restart", nil, "ci\u2011fixer"}, // non-breaking hyphen
		{"@ci\u200dfixer restart", nil, "ci\u200dfixer"}, // zero width joiner
		{"@ci\u200cfixer restart", nil, "ci\u200cfixer"}, // zero width non-joiner
		{"@ci-fix\u0435r restart", nil, "ci-fix\u0435r"}, // Cyrillic e
		{"@bob\u200bby hi", nil, "bob\u200bby"},          // zero width space
		{"@bob\u0301 hi", nil, "bob\u0301"},              // combining acute
		{"hi @ci\u2011fixer", nil, ""},
		{"@bob\u00bb hi", []string{"bob"}, "bob"},
		{"@bob\u2014 hi", nil, "bob\u2014"}, // an em dash is Pd
		// S3: the character after the whole run, trailing "-" included.
		{"@ci-/cd x", nil, "ci-/cd"},
		{"hi @ci-/cd", nil, ""},
		{"@ci--_x", nil, "ci--_x"},
		{"@ci-@b", nil, "ci-@b"},
		{"@ci-. go", []string{"ci"}, "ci"},
		// Escaping.
		{`\@alice`, nil, ""},
		{`\\@alice`, nil, ""},
		{`hi \@alice and @bob`, []string{"bob"}, ""},
		// Code.
		{"`@alice`", nil, ""},
		{"`@alice` @bob", []string{"bob"}, ""},
		{"`` @bob", []string{"bob"}, ""}, // an unpaired run is plain text
		{"`x` @bob `@c`", []string{"bob"}, ""},
		{"``@alice``", nil, ""},
		{"``a`@alice``", nil, ""},              // a single backtick does not close a double run
		{"`@alice", []string{"alice"}, ""},     // unpaired: plain text
		{"it`s @bob", []string{"bob"}, ""},     // ...
		{"`x\n@alice`", []string{"alice"}, ""}, // a span stays on one line
		{"``a` @b `c``", nil, ""},              // runs of other lengths inside a span
		{"\\`@a\\`", nil, ""},                  // a backslash does not escape a backtick
		{"```\n@alice\n```\n@bob", []string{"bob"}, ""},
		{"```go\n@alice\n", nil, ""}, // an unclosed fence runs to the end
		{"a ```@alice``` b", nil, ""},
		{" ```\n@alice", []string{"alice"}, ""}, // a fence starts the line
		// R4: fences of three or more backticks or tildes, closed by a run of
		// the same character at least as long and nothing else.
		{"~~~\n@alice\n~~~\n@bob", []string{"bob"}, ""},
		{"~~~~py\n@alice\n~~~\n@x\n~~~~~ \n@bob", []string{"bob"}, ""},
		{"````\n```\n@alice\n````\n@bob", []string{"bob"}, ""},
		{"```\n~~~\n@alice\n```\n@bob", []string{"bob"}, ""},
		{"```\n@alice\n``` x\n@y\n```\t\n@bob", []string{"bob"}, ""},
		{"~~\n@alice", []string{"alice"}, ""},
		{"```x``` @bob", []string{"bob"}, ""}, // a backtick in the info string: a span, not a fence
		{"```x`\n@bob", []string{"bob"}, ""},
		{"~~~x`\n@alice\n~~~\n@bob", []string{"bob"}, ""},          // a tilde fence may hold a backtick
		{"```\n@alice\n``` `\n@x\n```\n@bob", []string{"bob"}, ""}, // nor does it close one
		{"~~~\n@alice", nil, ""},
		{"@x ```\n@alice\n```", []string{"x", "alice"}, "x"},
		// Duplicates count once, first spelling kept.
		{"@Bob and @bob and @BOB", []string{"Bob"}, "Bob"},
		{"@a @b @a", []string{"a", "b"}, "a"},
		// The first thing in the text.
		{"  \n\t@ci-fixr restart the deploy", []string{"ci-fixr"}, "ci-fixr"},
		{"please @ci-fixr restart", []string{"ci-fixr"}, ""},
		{"@ci/cd @a", []string{"a"}, "ci/cd"},
		{"`@a` @b", []string{"b"}, ""},
		{"\\@a @b", []string{"b"}, ""},
		{"", nil, ""},
		// S2: an unknown first mention is reported even when refused.
		{"@ci_fixer restart", nil, "ci_fixer"},
		{"@ci-fixer/ restart", nil, "ci-fixer/"},
		{"\u200d@ci-fixr restart", nil, "ci-fixr"},
		{"\u200c @ci-fixr restart", []string{"ci-fixr"}, "ci-fixr"},
		{"\ufeff@ci-fixr restart", nil, "ci-fixr"},
		{"\u200b\n@ci-fixr restart", []string{"ci-fixr"}, "ci-fixr"},
		{"\u200d@bob hi @bob", []string{"bob"}, "bob"},
		{"@\u00e9lan go", nil, "\u00e9lan"},
		{"@" + long + "a go", nil, long + "a"},
		{"@" + long + long, nil, long + "a"},
		{"@-x go", nil, ""},
		{"@ go", nil, ""},
		{"@_x go", nil, ""},
		{"x @ci_fixer", nil, ""},
		{"`@ci_fixer`", nil, ""},
		// Invisible characters (Invisible) before the "@" and after it.
		{"\ufe0f@ci-fixr go", nil, "ci-fixr"},
		{"\u034f@ci-fixr go", nil, "ci-fixr"},
		{"\u3164@ci-fixr go", nil, "ci-fixr"},
		{"\u200b@ci-fixr go", nil, "ci-fixr"},
		{"\u00ad\u180e\U000E0020 @ci-fixr go", []string{"ci-fixr"}, "ci-fixr"},
		{"@\u200dci-fixr go", nil, "\u200dci-fixr"},
		{"@\ufe0f\u034fci-fixr go", nil, "\ufe0f\u034fci-fixr"},
		{"@\u200d go", nil, ""},
		// Nit: a refused first token resolves only when the same name is
		// also a valid mention later; spelled differently, it does not.
		{"\u3164@bob hi @bob", []string{"bob"}, "bob"},
		{"@\u200dbob hi @bob", []string{"bob"}, "\u200dbob"},
	} {
		names, first := Names(tc.text)
		if !slices.Equal(names, tc.names) || first != tc.first {
			t.Errorf("Names(%q) = %q, %q; want %q, %q", tc.text, names, first, tc.names, tc.first)
		}
	}
}

// Every candidate is a valid name in form, whatever the input.
func TestInvisible(t *testing.T) {
	for _, r := range []rune{' ', '\n', 0x00a0, 0x00ad, 0x034f, 0x061c, 0x115f, 0x1160, 0x17b4, 0x17b5, 0x180b, 0x180f,
		0x200b, 0x200c, 0x200d, 0x200f, 0x202a, 0x202e, 0x2060, 0x206f, 0x3164, 0xfe00, 0xfe0f, 0xfeff, 0xffa0,
		0x1bca0, 0x1bca3, 0x1d173, 0x1d17a, 0xe0000, 0xe0fff, 0x0301, 0x20dd} {
		if !Invisible(r) {
			t.Errorf("Invisible(%U) = false", r)
		}
	}
	for _, r := range []rune{'a', '@', '-', '`', 0x00e9, 0x0430, 0x2011, 0x00bb, 0x1f600, 0xe1000, 0xfffd} {
		if Invisible(r) {
			t.Errorf("Invisible(%U) = true", r)
		}
	}
}

func FuzzNames(f *testing.F) {
	for _, s := range []string{"@a", "x@b", "`@c`", "```\n@d", "@e/f", "\\@g", "@h-", "@\xff", "\xff@i", "~~~\n@j", "\u200d@k_", "@l\u200dm"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		names, first := Names(s)
		for _, n := range names {
			if n == "" || len(n) > maxName || !alnum(n[0]) || strings.HasSuffix(n, "-") {
				t.Fatalf("Names(%q) gave %q", s, n)
			}
			for i := range len(n) {
				if !alnum(n[i]) && n[i] != '-' {
					t.Fatalf("Names(%q) gave %q", s, n)
				}
			}
		}
		// first is a candidate, or the raw token the text starts with.
		if first != "" && !slices.Contains(names, first) &&
			!strings.HasPrefix(strings.TrimLeftFunc(s, Invisible), "@"+first) {
			t.Fatalf("Names(%q): first %q is neither a candidate nor the first token", s, first)
		}
		if strings.ContainsFunc(first, unicode.IsSpace) || utf8.RuneCountInString(first) > maxName+1 {
			t.Fatalf("Names(%q): first %q", s, first)
		}
	})
}
