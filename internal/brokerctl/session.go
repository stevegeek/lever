package brokerctl

import (
	"errors"
	"fmt"
	"time"

	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/sessionrec"
	"github.com/stevegeek/lever/v2/internal/state"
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
// lever does not vouch for: one started while the skill on disk could not
// be read, or one lever started on its own (FenceUnattendedSession) while
// the skill on disk was not the one the last recorded session started
// with. Like a restored conversation's, it matches no skill, so the remote
// proxy refuses contacts' posts until the agent next starts fresh at the
// operator's word. Records win by start time (sessionrec.Latest), so a host
// clock stepped back past the previous record's start lets that one win
// again.
const UncheckedSkill = "unchecked (fresh start lever made on its own)"

// FenceUnattendedSession runs right before a fresh session lever starts on
// its own: a resume whose next start is fresh (lever start over a stopped
// manager, the broker's certificate heal). The agent can bring such a start
// about and writes the tree that holds its skill, so the start must not
// carry the last recorded session's skill over to a skill the agent wrote.
// The caller makes sure no container of the agent is left, so nothing of
// the agent's writes the skill between this read and the start.
//
// When the skill on disk is the one the last recorded session started with
// (its content hash), nothing is written. Otherwise (it differs, or cannot
// be read) a session matching no skill (UncheckedSkill) is recorded, so
// contacts stay refused even if the old skill text is put back. An agent
// with no record keeps none: contacts are refused without one. An error
// means lever must not make the start.
func FenceUnattendedSession(app *config.App, st state.State, version, agent string) error {
	if StateInsideTree(app, st) {
		// No session record is kept there, and contacts are refused.
		return nil
	}
	recs, err := sessionrec.Latest(st.Sessions())
	if err != nil {
		return fmt.Errorf("reading the session record: %w", err)
	}
	prev, ok := recs[agent]
	if !ok {
		return nil
	}
	if hash, err := sessionrec.SkillHash(app, agent); err == nil && hash == prev.SkillHash {
		return nil
	}
	if err := sessionrec.Append(st.Sessions(), sessionrec.Record{
		Agent: agent, SkillHash: UncheckedSkill, Version: version, Started: time.Now().UTC(),
	}); err != nil {
		return fmt.Errorf("recording the unchecked session: %w", err)
	}
	return nil
}
