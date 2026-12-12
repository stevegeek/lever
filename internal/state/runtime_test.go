package state

import "testing"

func TestRuntimePaths(t *testing.T) {
	s := State{Dir: "/state"}
	for got, want := range map[string]string{
		s.RuntimeDir():                 "/state/runtime",
		s.RuntimeAgents():              "/state/runtime/agents.json",
		s.RuntimeLock():                "/state/runtime/agents.lock",
		s.RuntimeLocks():               "/state/runtime/locks",
		s.RuntimeEvents():              "/state/runtime/events.jsonl",
		s.RuntimeInstructions("alpha"): "/state/runtime/instructions/alpha.md",
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	if s.RuntimeAgents() == s.Agents() {
		t.Error("the runtime records share the spawn ledger's file")
	}
}
