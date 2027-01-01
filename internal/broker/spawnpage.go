package broker

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/mention"
	"github.com/stevegeek/lever/v2/internal/rooms"
)

// pageSpawnsPerHour is 3.6's limit on the agents one operator starts from
// the page, beside the template's own limits.
const pageSpawnsPerHour = 10

// pageSpawn is POST PathOperatorAgentSpawn with a login: the host's `lever
// agent spawn`, from the page (plan 4.8). The same route and checks, plus:
// the login is an operator; the page cannot choose grants (Obtain), a
// creator (By) or an input (Input); the task holds no control or hidden character; and 10
// starts an hour for the login. The spawn runs with the operator's
// templates and limits, but its audit lines and the record's creator name
// the login (remote:<login>), so the manager cannot reach the agent by
// itself and the info modal names who started it. A system line goes into
// the agent's room of two with the caller.
func (b *Broker) pageSpawn(w http.ResponseWriter, r *http.Request, req SpawnRequest) {
	login := req.Login
	actor := chatActor(login)
	if b.roomOperator(login) != nil {
		b.audit("agent", actor, "deny", "spawn from the page: not an operator")
		refuse(w, ReasonRoomNotAllowed, "only an operator starts agents", http.StatusForbidden)
		return
	}
	if len(req.Obtain) > 0 || req.By != "" || req.Input != "" {
		b.audit("agent", actor, "deny", "spawn from the page: obtain, by or input")
		refuse(w, ReasonBadRequest, "bad request: the page may not choose grants, a creator or an input", http.StatusBadRequest)
		return
	}
	if req.Task != "" {
		if !pageTaskText(req.Task) {
			b.audit("agent", actor, "deny", "spawn from the page: task: a control or hidden character")
			refuse(w, ReasonBadTask, "the task holds a control or hidden character, or is not valid text", http.StatusBadRequest)
			return
		}
	}
	// Every attempt that passed the checks above counts, whether it then
	// starts or not: checked and counted in one step, so parallel starts
	// cannot pass the limit together.
	if !b.pageSpawns.take(strings.ToLower(login), b.now(), 0, pageSpawnsPerHour, 0) {
		b.audit("agent", actor, "deny", "spawn from the page: rate limited")
		refuse(w, ReasonRateLimited, fmt.Sprintf("rate limited: at most %d agents an hour from the page", pageSpawnsPerHour), http.StatusTooManyRequests)
		return
	}
	b.audit("agent", actor, "allow", "spawn from the page: template "+boundedLogin(req.Template))
	req.Login = ""
	cw := newCaptureWriter()
	b.spawnAgentWith(r.Context(), cw, req, operatorActor, spawnExtras{as: actor})
	if cw.code == http.StatusOK {
		var res SpawnResponse
		if json.Unmarshal(cw.body.Bytes(), &res) == nil && res.Name != "" {
			b.audit("agent", actor, "allow", "spawn from the page: started "+res.Name)
			// The room of two exists only when the table has the agent.
			dm := rooms.DirectKey(res.Name, login)
			if _, ok := b.roomq().Members(dm); ok {
				b.roomSystem(r.Context(), dm, b.partyWords(rooms.User(login), false)+" started "+res.Name+" from the template "+res.Template)
			}
		}
	}
	cw.replay(w)
}

// pageTaskText is msgstore.CheckText's character rules for a task, whose
// size agentrt.CheckTask bounds instead (a task may be longer than a
// message): valid UTF-8, no control character but newline and tab, no
// hidden character, and no invisible first character.
func pageTaskText(task string) bool {
	if !utf8.ValidString(task) {
		return false
	}
	for _, r := range task {
		if r != '\n' && r != '\t' && unicode.IsControl(r) || ids.Hidden(r) {
			return false
		}
	}
	r, _ := utf8.DecodeRuneInString(strings.TrimLeftFunc(task, unicode.IsSpace))
	return !mention.Invisible(r)
}
