package mention

import (
	"slices"
	"strings"
	"testing"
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
		{"é@a", []string{"a"}, ""}, // only ASCII letters block a start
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
		{"@" + long + "a", nil, ""}, // too long: no candidate
		{"@" + long + "-", []string{long}, long},
		{"@" + long + "-x", []string{long}, long}, // 63 characters, then "-"
		{"@" + long[:62] + "-b", []string{long[:62]}, long[:62]},
		// What may follow the name.
		{"@alice.", []string{"alice"}, "alice"},
		{"@alice:", []string{"alice"}, "alice"},
		{"@alice!", []string{"alice"}, "alice"},
		{"@alice\n", []string{"alice"}, "alice"},
		{"@alice_x", nil, ""},
		{"@ci/cd is green", nil, ""},
		{"see @types/node", nil, ""},
		{"@a@b", nil, ""},
		{"@a.b", []string{"a"}, "a"},
		{"@aé", []string{"a"}, "a"},
		// Escaping.
		{`\@alice`, nil, ""},
		{`\\@alice`, nil, ""},
		{`hi \@alice and @bob`, []string{"bob"}, ""},
		// Code.
		{"`@alice`", nil, ""},
		{"`@alice` @bob", []string{"bob"}, ""},
		{"`` @bob", nil, ""}, // a double run is one delimiter, unclosed here
		{"`x` @bob `@c`", []string{"bob"}, ""},
		{"``@alice``", nil, ""},
		{"``a`@alice``", nil, ""},             // a single backtick does not close a double run
		{"`@alice", nil, ""},                  // unpaired: to the end of the line
		{"`x\n@alice", []string{"alice"}, ""}, // ... and no further
		{"```\n@alice\n```\n@bob", []string{"bob"}, ""},
		{"```go\n@alice\n", nil, ""}, // an unclosed fence runs to the end
		{"a ```@alice``` b", nil, ""},
		{" ```\n@alice", []string{"alice"}, ""}, // a fence starts the line
		{"@x ```\n@alice\n```", []string{"x", "alice"}, "x"},
		// Duplicates count once, first spelling kept.
		{"@Bob and @bob and @BOB", []string{"Bob"}, "Bob"},
		{"@a @b @a", []string{"a", "b"}, "a"},
		// The first thing in the text.
		{"  \n\t@ci-fixr restart the deploy", []string{"ci-fixr"}, "ci-fixr"},
		{"please @ci-fixr restart", []string{"ci-fixr"}, ""},
		{"@ci/cd @a", []string{"a"}, ""},
		{"`@a` @b", []string{"b"}, ""},
		{"\\@a @b", []string{"b"}, ""},
		{"", nil, ""},
	} {
		names, first := Names(tc.text)
		if !slices.Equal(names, tc.names) || first != tc.first {
			t.Errorf("Names(%q) = %q, %q; want %q, %q", tc.text, names, first, tc.names, tc.first)
		}
	}
}

// Every candidate is a valid name in form, whatever the input.
func FuzzNames(f *testing.F) {
	for _, s := range []string{"@a", "x@b", "`@c`", "```\n@d", "@e/f", "\\@g", "@h-", "@\xff", "\xff@i"} {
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
		if first != "" && !slices.Contains(names, first) {
			t.Fatalf("Names(%q): first %q not in %q", s, first, names)
		}
	})
}
