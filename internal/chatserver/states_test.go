package chatserver

import (
	"testing"
	"time"
)

// presence serves a word for a minute, only of the agents asked for, and
// says how long the instance has been silent.
func TestPresenceRead(t *testing.T) {
	var p presence
	now := time.Now()
	keep := map[string]bool{"a": true}
	if got := p.read(now, keep); got.Age != -1 || got.Agents != nil {
		t.Fatalf("never heard from: %+v", got)
	}
	p.heard(now)
	p.report(now, map[string]string{"a": AgentWorking, "b": AgentIdle})
	if got := p.read(now.Add(5*time.Second), keep); got.Age != 5 || len(got.Agents) != 1 || got.Agents["a"] != AgentWorking {
		t.Fatalf("read %+v", got)
	}
	if got := p.read(now.Add(StateKeep+time.Second), keep); got.Age != 61 || got.Agents != nil {
		t.Fatalf("an old word is served: %+v", got)
	}
	for _, s := range []string{"", "Working", "reading mail", "unreachable"} {
		if ValidAgentState(s) {
			t.Errorf("%q is a state", s)
		}
	}
}
