package brokerctl

import (
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/config"
)

// The limits reach the broker; who may be written to is the rooms
// table's, so the config carries no contact list.
func TestAgentMessagesConfig(t *testing.T) {
	app := &config.App{Name: "hello", Tree: t.TempDir(), Remote: config.Remote{Enabled: true,
		AllowedUsers:  []config.RemoteUser{{Login: "op@x"}, {Login: "C@Example.com", Tier: config.TierContact, Agents: []string{"w1"}}},
		AgentMessages: config.AgentMessages{Enabled: true}}}
	got := AgentMessages(app)
	if !got.Enabled || got.FollowUpAfter != 24*time.Hour || got.MaxChars != 4000 {
		t.Fatalf("%+v", got)
	}
	app.Remote.AgentMessages.Enabled = false
	if got := AgentMessages(app); got.Enabled || got.MaxChars != 0 {
		t.Fatalf("off: %+v", got)
	}
}

// max_open reaches the broker: the instance value, and a map of only the
// agents whose own value differs.
func TestAgentMessagesConfigMaxOpen(t *testing.T) {
	app := &config.App{Name: "hello", Tree: t.TempDir(), Workers: []config.Worker{{Name: "w1"}, {Name: "w2"}},
		Remote: config.Remote{Enabled: true,
			AllowedUsers:  []config.RemoteUser{{Login: "op@x"}, {Login: "c@x", Tier: config.TierContact, Agents: []string{"w1", "hello"}}},
			AgentMessages: config.AgentMessages{Enabled: true}}}
	if got := AgentMessages(app); got.MaxOpen != 2 || got.MaxOpenFor != nil {
		t.Fatalf("default: max_open %d, per agent %v", got.MaxOpen, got.MaxOpenFor)
	}
	app.Remote.AgentMessages.MaxOpen = 3
	app.Manager.AgentMessages.MaxOpen = 5
	app.Workers[0].AgentMessages.MaxOpen = 1
	app.Workers[1].AgentMessages.MaxOpen = 3
	got := AgentMessages(app)
	if got.MaxOpen != 3 || len(got.MaxOpenFor) != 2 || got.MaxOpenFor["hello"] != 5 || got.MaxOpenFor["w1"] != 1 {
		t.Fatalf("max_open %d, per agent %v", got.MaxOpen, got.MaxOpenFor)
	}
}
