package brokerctl

import (
	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/config"
)

// AgentMessages is remote.agent_messages as the broker enforces it on
// chat_send. Who an agent may write to is the rooms table's; this is only
// whether it may start a message to a contact, and the limits.
func AgentMessages(app *config.App) broker.AgentMessagesConfig {
	if !app.AgentMessagesOn() {
		return broker.AgentMessagesConfig{}
	}
	c := broker.AgentMessagesConfig{Enabled: true, FollowUpAfter: app.EffectiveAgentFollowUpAfter(), MaxChars: app.EffectiveAgentMaxChars(),
		MaxOpen: app.EffectiveAgentMaxOpen("")}
	// Only a contact's agents (the manager or a worker) ever start a
	// message; a template instance is never listed.
	for _, name := range append([]string{app.Name}, workerNames(app)...) {
		if n := app.EffectiveAgentMaxOpen(name); n != c.MaxOpen {
			if c.MaxOpenFor == nil {
				c.MaxOpenFor = map[string]int{}
			}
			c.MaxOpenFor[name] = n
		}
	}
	return c
}

func workerNames(app *config.App) []string {
	out := make([]string, 0, len(app.Workers))
	for _, w := range app.Workers {
		out = append(out, w.Name)
	}
	return out
}
