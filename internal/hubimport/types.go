// Package hubimport reads the chat history a 1.x install kept in the hub's
// DMs, so the upgrade can copy it into lever's own chat store once. It holds
// the only code that still signs in to the hub as a remote login (the login
// driver, over hubauth) and the jail dial that reaches the hub. Nothing on a
// web request path imports it: the remote proxy answers every request itself.
package hubimport

import (
	"context"
	"regexp"
	"time"

	"github.com/stevegeek/lever/internal/remoteproxy"
)

// The import writes the chat page's audit lines.
type (
	AuditLine = remoteproxy.AuditLine
	Decision  = remoteproxy.Decision
	ChatError = remoteproxy.ChatError
)

// ChatMessage is one row of an old hub DM: from the person ("in") or the
// agent ("out").
type ChatMessage struct {
	Dir  string    `json:"dir"`
	Text string    `json:"text"`
	Time time.Time `json:"time"`
}

// ChatAgentSummary is the broker's word that login has a room with an
// agent.
type ChatAgentSummary struct{}

// Login audit decisions.
const (
	DecisionHubSession       Decision = "hub-session"
	DecisionHubSessionFailed Decision = "hub-session-failed"
	// DecisionHubSessionRefused: the login has no recorded hub user, or the
	// hub's session belongs to another one.
	DecisionHubSessionRefused Decision = "hub-session-refused"
)

// SessionSource hands out hub web sessions per login.
type SessionSource interface {
	// Cookie returns the scion_sess value for a login, logging in on first
	// use. Concurrent callers must share one attempt.
	Cookie(ctx context.Context, login string) (string, error)
	// Invalidate drops a session the hub rejected. The cookie names which
	// one, so a late request cannot discard a session a renewal just installed.
	Invalidate(login, cookie string)
}

// chatBackendWait bounds one broker call.
const chatBackendWait = 30 * time.Second

// maxAuditFieldLen caps hub or caller text in one audit field.
const maxAuditFieldLen = 200

func truncateAudit(v string) string {
	if len(v) <= maxAuditFieldLen {
		return v
	}
	return v[:maxAuditFieldLen] + "…"
}

// validHubID reports whether a hub id is safe to put in a URL path. Hub ids
// are UUIDs; anything with a separator is refused rather than escaped.
func validHubID(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for _, c := range []byte(s) {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

// agentNameRE is an agent name as config allows it.
var agentNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
