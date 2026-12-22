package host

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/brokerctl"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/state"
	"github.com/stevegeek/lever/internal/termsafe"
)

// Doctor rows of the chat hub (T2083): the hub rooms an agent instance
// joined or ignored, and the operator record.

// hubDetail is the "chat" row's words on chat.hub: the hub rooms joined, the
// rooms of the directory not joined by why, and whether the directory gives
// the hub its pinned key. "" with no chat.hub.
func hubDetail(h *broker.ChatHubStatus) string {
	if h == nil {
		return ""
	}
	s := fmt.Sprintf("; hub rooms: %d joined", h.Joined)
	if len(h.Ignored) > 0 {
		var parts []string
		for _, why := range slices.Sorted(maps.Keys(h.Ignored)) {
			if len(parts) == 10 {
				break
			}
			parts = append(parts, fmt.Sprintf("%s %d", termsafe.Sanitize(boundedField(why)), h.Ignored[why]))
		}
		s += ", not joined: " + strings.Join(parts, ", ")
	}
	switch h.HubKey {
	case broker.HubKeyMatch:
		s += "; the hub's key matches its pin"
	case broker.HubKeyMismatch:
		s += "; the hub's key does not match its pin"
	default:
		s += "; the hub is in no room of this instance"
	}
	return s
}

// checkOperatorSeen reports the record of messages delivered as an
// operator's from another instance (the replay record): private and the
// caller's, or the broker counts no message as an operator's.
func checkOperatorSeen(app *config.App, st state.State) checkResult {
	const name = "operator record"
	if !app.Chat.Central() || brokerctl.StateInsideTree(app, st) {
		return checkResult{name, true, "none: chat is not on a central server", ""}
	}
	p := brokerctl.OperatorSeenPath(st)
	fi, err := os.Lstat(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return checkResult{name, true, "no operator message from another instance delivered yet", ""}
	case err != nil:
		return checkResult{name, false, "cannot read " + stateRel(st, p) + ": " + termsafe.Sanitize(err.Error()) + "; no message counts as an operator's", "check " + p}
	case !fi.Mode().IsRegular():
		return checkResult{name, false, stateRel(st, p) + " is not a regular file (a symlink?); no message counts as an operator's", "move " + p + " aside; the broker writes a new one"}
	case fi.Mode().Perm()&0o077 != 0:
		return checkResult{name, false, fmt.Sprintf("%s is %v: another user may read or change it", stateRel(st, p), fi.Mode().Perm()), "chmod 600 " + p}
	}
	if owner, ok := fileOwner(fi); ok && owner != os.Getuid() {
		return checkResult{name, false, fmt.Sprintf("%s belongs to uid %d, not to you (uid %d)", stateRel(st, p), owner, os.Getuid()), "check " + p}
	}
	return checkResult{name, true, stateRel(st, p) + " (0600)", ""}
}
