package brokerctl

import (
	"errors"
	"time"

	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/sessionrec"
	"github.com/stevegeek/lever/internal/state"
)

// errSessionInsideTree: no session record is kept when the state directory
// is inside the tree, where an agent could write it (contacts are refused
// anyway, see checkContactGate).
var errSessionInsideTree = errors.New("session record: the state directory is inside the tree; not recorded")

// BeginSession notes the skill on disk for agent before lever creates it,
// and returns what records that fresh start once the create succeeded. The
// hash is taken before the create so a skill written while the agent boots
// is never recorded as the one it read. An unreadable skill is not
// recorded: the agent has no record, and the remote proxy refuses contacts'
// posts to it.
func BeginSession(app *config.App, st state.State, version, agent string) (commit func() error) {
	if StateInsideTree(app, st) {
		return func() error { return errSessionInsideTree }
	}
	hash, herr := sessionrec.SkillHash(app, agent)
	return func() error {
		if herr != nil {
			return herr
		}
		return sessionrec.Append(st.Sessions(), sessionrec.Record{
			Agent: agent, SkillHash: hash, Version: version, Started: time.Now().UTC(),
		})
	}
}

// UncheckedSkill is the session record's skill hash for a fresh session
// lever could not record on a skill (the skill on disk could not be read).
// Like a restored conversation's, it matches no skill, so the remote proxy
// refuses contacts' posts until the agent next starts fresh on a readable
// skill. Records win by start time (sessionrec.Latest), so a host clock
// stepped back past the previous record's start lets that one win again.
const UncheckedSkill = "unchecked (fresh start lever made on its own)"
