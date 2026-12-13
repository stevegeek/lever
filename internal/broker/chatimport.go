package broker

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
)

// The upgrade's import of the hub's chat history (plan 5.2). The upgrade
// apply reads each login's DM with each agent from the hub, with that
// login's own hub session, and hands the rows here one room at a time. The
// broker decides the room, checks each row, signs each kept row in the
// import form (identity.SignImport) and posts it to the chat server marked
// imported: an ordinary write by the room's owner, with no route of its
// own on the chat server. An imported row never verifies as a delivery,
// never reaches an agent, and never counts as unread.

// PathOperatorChatImport is apply's hub-chat-import step on the operator
// socket.
const PathOperatorChatImport = "/operator/chat/import" // POST

// ReasonChatImportOff refuses a contact's import while agent messages are
// on: its hub DM holds agent rows the old fence never showed it.
const ReasonChatImportOff = "import-off" // 403

const (
	// chatImportBodyLimit bounds an import: at most 4 MiB of text as JSON
	// carries it, and the rows' other fields.
	chatImportBodyLimit = 8 << 20
	// chatImportRows is the most rows one room keeps from an import, the
	// newest.
	chatImportRows = 2000
	// chatImportSkew is how far past now an imported row's time may be.
	chatImportSkew = 5 * time.Minute
)

// importSourceRE is a row's id at the hub: the import derives the row's
// message id from it (ids.ImportedMessage), so the same row is the same
// message on every run.
var importSourceRE = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

// ChatImportRow is one row of old hub history: its id at the hub, which
// side wrote it ("user": the login, "agent": the agent), its text and its
// time. Nothing else is read from the hub.
type ChatImportRow struct {
	Source string    `json:"source"`
	From   string    `json:"from"`
	Text   string    `json:"text"`
	Time   time.Time `json:"time"`
}

// ChatImportRequest is the body of POST PathOperatorChatImport: the rows
// of login's DM with agent.
type ChatImportRequest struct {
	Login string          `json:"login"`
	Agent string          `json:"agent"`
	Rows  []ChatImportRow `json:"rows"`
}

// ChatImportResponse answers an import: the rows stored (or already
// stored by an earlier run) and the rows skipped.
type ChatImportResponse struct {
	Imported int `json:"imported"`
	Skipped  int `json:"skipped"`
}

// handleOperatorChatImport writes one room's old hub history. The room is
// login's DM with agent, and login must be allowed to post there. A row
// that fails a check (another sender, no usable id, no time or one past now
// and chatImportSkew, text the store refuses, an id given twice) is skipped, never the whole room, so a
// row planted in the hub cannot stop the upgrade. The newest
// chatImportRows rows are kept, in time order.
func (b *Broker) handleOperatorChatImport(w http.ResponseWriter, r *http.Request) {
	var req ChatImportRequest
	if err := decodeBody(w, r, chatImportBodyLimit, &req); err != nil {
		b.audit("chat", "lever", "deny", "import: bad body")
		refuse(w, ReasonChatBadRequest, "bad request", http.StatusBadRequest)
		return
	}
	actor := chatActor(req.Login)
	if b.chatOn() != nil {
		b.chatUnavailable(w, actor, "import", errChatOff)
		return
	}
	if req.Login == "" || !IsAgentName(req.Agent) || b.rooms.Tier(req.Login) == "" {
		b.chatRefuseRoom(w, actor, "import")
		return
	}
	user := rooms.User(req.Login)
	room := rooms.DM(req.Agent, user.Name)
	if !b.rooms.May(user, rooms.Post, room) || !b.rooms.May(rooms.Agent(req.Agent), rooms.Post, room) {
		b.chatRefuseRoom(w, actor, "import")
		return
	}
	if b.agentMsgs.Enabled && b.rooms.Tier(user.Name) == rooms.TierContact {
		b.audit("chat", actor, "deny", "import "+req.Agent+": a contact with agent messages on")
		refuse(w, ReasonChatImportOff, "no import for a contact while agent messages are on", http.StatusForbidden)
		return
	}
	inst, id := b.chatID.ID(), b.roomID(room)
	type row struct {
		ChatImportRow
		from string
	}
	rows := make([]row, 0, len(req.Rows))
	seen := make(map[string]bool, len(req.Rows))
	latest := b.now().Add(chatImportSkew)
	for _, m := range req.Rows {
		var from string
		switch m.From {
		case "user":
			from = b.fullParty(user)
		case "agent":
			from = b.fullParty(rooms.Agent(req.Agent))
		default:
			continue
		}
		if !importSourceRE.MatchString(m.Source) || seen[m.Source] || m.Time.IsZero() ||
			m.Time.UTC().Year() < 1 || m.Time.UTC().Year() > 9999 || m.Time.After(latest) || msgstore.CheckText(m.Text, msgstore.MaxText) != nil {
			continue
		}
		seen[m.Source] = true
		rows = append(rows, row{m, from})
	}
	slices.SortStableFunc(rows, func(x, y row) int { return x.Time.Compare(y.Time) })
	if len(rows) > chatImportRows {
		rows = rows[len(rows)-chatImportRows:]
	}
	// The room's posts are stored in order: a live post waits for the
	// import, and the import for it. The lock is held for the whole
	// import, up to chatImportRows posts to the chat server, at the
	// upgrade.
	rl := b.lockFor("room\x00" + room)
	rl.Lock()
	defer rl.Unlock()
	ans := ChatImportResponse{Skipped: len(req.Rows) - len(rows)}
	for _, m := range rows {
		msg := msgstore.Message{ID: ids.ImportedMessage(inst, id, m.Source), Room: id, From: m.from, Text: m.Text,
			Time: m.Time.UTC(), Imported: true}
		if msg.ID == "" {
			b.chatUnavailable(w, actor, "import "+req.Agent, errors.New("no message id for an imported row"))
			return
		}
		msg.Sig = b.chatID.SignImport(identity.ImportFields{ID: msg.ID, Room: msg.Room, From: msg.From, Time: msg.Time, Text: msg.Text})
		ctx, cancel := context.WithTimeout(r.Context(), chatCallTimeout)
		_, err := b.chat.Post(ctx, msg)
		cancel()
		var ce *chatclient.Error
		switch {
		case err == nil:
			ans.Imported++
		case errors.As(err, &ce) && ce.Status == http.StatusConflict:
			// The row's id holds another row: skip it, as a bad row is
			// skipped. Any other refusal fails the import: the rows were
			// checked here, so it is not one row's fault.
			ans.Skipped++
		default:
			// Rows stored so far stay: a run again stores each once more
			// under the same id, which the server answers as stored.
			b.chatUnavailable(w, actor, "import "+req.Agent, err)
			return
		}
	}
	b.audit("chat", actor, "allow", "import "+req.Agent, "rows", ans.Imported, "skipped", ans.Skipped)
	writeJSON(w, ans)
}
