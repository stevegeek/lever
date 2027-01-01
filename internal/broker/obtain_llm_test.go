package broker

import (
	"reflect"
	"testing"

	"github.com/stevegeek/lever/v2/internal/broker/rules"
)

// T2032: spawn --obtain narrows an agent to the tools it names, but the llm
// grant of an api-key template stays, so the agent can still call its model;
// naming it as well changes nothing.
func TestAgentObtainKeepsTheLLMGrant(t *testing.T) {
	llm := rules.Grant{Tool: ReservedLLMTool, Op: ReservedLLMOp}
	tmpl := TemplateSpec{Name: "research", Obtain: []rules.Grant{{Tool: "db", Op: "read"}, {Tool: "web", Op: "search"}, llm}}
	for _, chosen := range [][]GrantRef{
		{{Tool: "web", Op: "search"}},
		{{Tool: "web", Op: "search"}, {Tool: ReservedLLMTool, Op: ReservedLLMOp}},
	} {
		got := agentObtain(tmpl, AgentRecord{Obtain: chosen})
		if len(got) != 2 || !reflect.DeepEqual(got[0], rules.Grant{Tool: "web", Op: "search"}) || !reflect.DeepEqual(got[1], llm) {
			t.Errorf("obtain %v: got %v", chosen, got)
		}
	}
	// A subscription template has no llm grant, and none is added.
	sub := TemplateSpec{Name: "s", Obtain: []rules.Grant{{Tool: "db", Op: "read"}, {Tool: "web", Op: "search"}}}
	if got := agentObtain(sub, AgentRecord{Obtain: []GrantRef{{Tool: "db", Op: "read"}}}); len(got) != 1 {
		t.Errorf("subscription: got %v", got)
	}
}
