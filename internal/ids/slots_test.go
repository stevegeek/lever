package ids

import (
	"strings"
	"testing"
)

const slotOwner = "8c1f0a52-3b7e-4c19-9a55-0d2f6b7e41aa"

func TestSlots(t *testing.T) {
	const peer = "1b2c3d4e-5f60-4718-8293-a4b5c6d7e8f9"
	cases := []struct{ got, want string }{
		{DirectSlot("scheduler", "op@example.com"), "direct/scheduler/op@example.com"},
		{DirectSlot("scheduler", "Op@Example.COM"), "direct/scheduler/op@example.com"},
		{DirectSlot("Scheduler", "op@example.com"), ""},
		{DirectSlot("scheduler", "op/x@example.com"), ""},
		{DirectSlot("scheduler", "op:x"), ""},
		{DirectSlot("scheduler", ""), ""},
		{DirectSlot("scheduler", "a\xffb"), ""},
		{DirectSlot("a/b", "op"), ""},
		{AgentsSlot("ci-fixer"), "agents/ci-fixer"},
		{AgentsSlot("-x"), ""},
		{AgentsSlot("a/b"), ""},
		{NamedSlot("review"), "named/review"},
		{NamedSlot("Review"), ""},
		{NamedSlot(strings.Repeat("a", 64)), ""},
		{RemoteSlot("scheduler", peer), "remote/scheduler/" + peer},
		{RemoteSlot("scheduler", strings.ToUpper(peer)), ""},
		{RemoteSlot("scheduler", peer+"/x"), ""},
	}
	for i, c := range cases {
		if c.got != c.want {
			t.Errorf("case %d: %q, want %q", i, c.got, c.want)
		}
	}
}

// TestSlotIDsAreNew: a slot id never equals an id of an earlier key form,
// and the four slot kinds never collide.
func TestSlotIDsAreNew(t *testing.T) {
	old := map[string]bool{}
	for _, k := range []string{"dm:scheduler:op@example.com", "agent:ci-fixer", "room:review", "page:00112233445566778899aabbccddeeff"} {
		old[Room(slotOwner, k)] = true
	}
	seen := map[string]string{}
	for _, s := range []string{
		DirectSlot("scheduler", "op@example.com"), AgentsSlot("ci-fixer"), NamedSlot("review"),
		RemoteSlot("scheduler", "1b2c3d4e-5f60-4718-8293-a4b5c6d7e8f9"),
		AgentsSlot("review"), NamedSlot("ci-fixer"),
	} {
		if strings.Contains(s, ":") {
			t.Fatalf("slot %q holds a colon", s)
		}
		id := Room(slotOwner, s)
		if !ValidRoom(id) || old[id] {
			t.Fatalf("slot %q: id %q", s, id)
		}
		if prev, ok := seen[id]; ok {
			t.Fatalf("slots %q and %q share an id", prev, s)
		}
		seen[id] = s
	}
}
