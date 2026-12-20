package mention

import (
	"reflect"
	"strings"
	"testing"
)

func quals(text string) []string {
	var out []string
	for _, f := range Qualified(text) {
		out = append(out, f.Agent+"@"+f.Instance)
	}
	return out
}

func TestQualified(t *testing.T) {
	long := strings.Repeat("a", 64)
	for _, tc := range []struct {
		text string
		want []string
	}{
		{"@planner@acme please look", []string{"planner@acme"}},
		{"hi @planner@acme.", []string{"planner@acme"}},
		{"(@planner@acme) and @Coder@Beta-2, thanks", []string{"planner@acme", "Coder@Beta-2"}},
		{"@planner@acme @PLANNER@ACME", []string{"planner@acme"}}, // the same twice is one
		{"@planner@acme and @planner@other", []string{"planner@acme", "planner@other"}},
		// Not mentions: no second name, a trailing hyphen, a name too long,
		// a plain local mention, an address, a path, code.
		{"@planner and @acme", nil},
		{"@planner@", nil},
		{"@planner-@acme", nil},
		{"@planner@acme-", nil},
		{"@" + long + "@acme", nil},
		{"mail me: bob@planner@acme", nil},
		{"alice@planner@acme", nil},
		{"@planner@acme_x", nil},
		{"@planner@acme/x", nil},
		{"@planner@acme@x", nil},
		{"`@planner@acme`", nil},
		{"```\n@planner@acme\n```\n", nil},
		{"\\@planner@acme", nil},
		{"@planner@acmé", nil},  // a lookalike letter next to the name
		{"@planner@‍acme", nil}, // a hidden joiner
	} {
		if got := quals(tc.text); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q: %v, want %v", tc.text, got, tc.want)
		}
	}
}

// A foreign mention is never a local one: Names sees no candidate in it, so
// a local agent of the same name cannot be reached by naming the foreign one.
func TestQualifiedIsNoLocalMention(t *testing.T) {
	names, _ := Names("see @planner@acme and @coder")
	if !reflect.DeepEqual(names, []string{"coder"}) {
		t.Fatalf("names %v", names)
	}
	names, first := Names("@planner@acme hi")
	if len(names) != 0 || first != "planner@acme" {
		t.Fatalf("names %v first %q", names, first)
	}
}
