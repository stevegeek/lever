package remoteproxy

import (
	"strings"

	"github.com/stevegeek/lever/v2/internal/config"
)

// A hub's page (config hub:, lever hub serve): the chat page and the rooms
// of the hub's operators, with no agent. Config.Hub switches the page on
// without a manager; the route table then holds no row that names, lists,
// starts, wakes or reaches an agent, nor voice (hubRow), so those paths are
// a 404 whatever else the Config sets.

// isHub reports a hub's page (Config.Hub).
func (g *gate) isHub() bool { return g.cfg.Hub != "" }

// pageOn reports whether the chat page is served: a manager's or a hub's.
func (c Config) pageOn() bool { return c.ChatAgent != "" || c.Hub != "" }

// hubRow reports whether a hub keeps the row: the page and its assets, the
// manifest, the agent list (always empty), the events, the rooms rows, the
// files of messages, and push with its service worker (each a 404 unless Config.Push is set).
// Any other action, and any row whose pattern names an agent, is dropped.
func hubRow(r route) bool {
	switch r.act {
	case ActPage, ActChat, ActRoomEdit, ActPush, ActFiles, ActFrame:
	default:
		return false
	}
	return !strings.Contains(r.pattern, "{agent}") && !strings.Contains(r.pattern, "{name}") &&
		!strings.HasPrefix(r.pattern, "/lever/go/")
}

// hubViewer is a hub login's viewer: its tier and no agent. A hub has no
// contacts (config refuses them), so any login that is not an operator has
// no tier.
func (g *gate) hubViewer(login string) viewer {
	if g.tierFor(login) != config.TierOperator {
		return viewer{login: login}
	}
	return viewer{login: login, tier: config.TierOperator}
}

// hubAgents is a hub's agent list: the login, its tier, no agent. No agent
// records are read.
func hubAgents(v viewer) agentsAnswer {
	return agentsAnswer{Login: v.login, Tier: v.tier, Agents: []agentEntry{}}
}
