// Package hubread reads a Lever 1.x hub for lever-upgrade-1x export: the
// agent records of lever's hub project, and the chat history each login
// kept in its DMs with the agents, read with that login's own hub session
// (the login driver, over a lever-signed assertion) through the jail dial
// that reaches the hub. Only internal/upgrade1x imports it.
package hubread

import (
	"context"
	"regexp"

	"github.com/stevegeek/lever/internal/remoteproxy"
)

// The import writes the remote proxy's audit lines.
type (
	AuditLine = remoteproxy.AuditLine
	Decision  = remoteproxy.Decision
)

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
