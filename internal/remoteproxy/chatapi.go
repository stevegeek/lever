package remoteproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/mention"
	"github.com/stevegeek/lever/internal/msgstore"
)

// The room routes. The broker keeps every room (on the chat server) and
// decides every request by its rooms table; the proxy only says who asks.
// It passes the login the gate verified, and never a body, query or header
// value in its place. It makes no room decision of its own: a broker 403 is
// the page's 403, for an operator and a contact alike, and an unknown room
// reads the same as a room the login may not read.
//
//	GET  /lever/api/rooms                                   200 {rooms}
//	GET  /lever/api/rooms/{room}/messages?before=&limit=    200 ChatPage
//	POST /lever/api/rooms/{room}/messages {text, key, wholeRoom?, files?}  201 new, 200 replay
//	POST /lever/api/rooms/{room}/read {id}                  204
//	POST /lever/api/rooms/{room}/files (a form)             201 ChatUpload (files.go)
//	DELETE /lever/api/rooms/{room}/files/{id}               204
//	GET  /lever/api/rooms/{room}/messages/{id}/files/{n}    the file, to keep
//	GET  /lever/api/rooms/{room}/messages/{id}/files/{n}/view  a picture or a text, to show
//	GET  /lever/api/events                                  SSE (chatevents.go)
//
// The answers' JSON fields, for the page:
//
//	{rooms}:     rooms: [ChatRoom]
//	ChatRoom:    id, name, shape, source, canPost (membership), canChange,
//	             contacts, members: [ChatMember], unread, last: ChatMessage
//	ChatMember:  kind, name, handle, tier, login (an operator's reading
//	             only), state
//	ChatPage:    messages: [ChatMessage] (oldest first), more, read, unread
//	ChatMessage: id, seq, kind, fromKind, from, tier, mine, to, text, time,
//	             states, imported, files: [ChatFile], previewsOff
//	ChatFile:    n, name, size, kind, preview
//	ChatUpload:  id, name, size
//	ChatSent:    message, unresolved, replay (201 new, 200 replay)
//	errors:      error, and handles and first on unknown_mention
//
// Every field the page reads or sends is camelCase; the broker's own JSON
// (snake_case) never reaches the page as it is.
//
// History pages only back, by before (a seq): there is no after=, so each
// "update" fetches the newest page again. A room list's last.text is a
// preview, cut short.
//
// The route table (routes.go) has already applied the method, origin and
// body rules. Errors are {"error": "<word>"}, the word from a fixed list:
// no broker or backend text reaches the page.

const (
	chatEventsPath = "/lever/api/events"
	// chatPostLimit bounds a post: 16,000 characters of up to four bytes,
	// JSON-escaped, fit with room to spare.
	chatPostLimit = 256 << 10
	// chatReadLimit bounds a read mark's body.
	chatReadLimit = 4 << 10
	// chatPageMax is the most messages one page may ask for (the broker's
	// cap is the same).
	chatPageMax = 200
	// chatBackendWait bounds one backend call for a page request.
	chatBackendWait = 30 * time.Second
	// chatFilesWait bounds a post with files, which the broker stores on the
	// chat server first.
	chatFilesWait = 10 * time.Minute
	// maxChatIDLen bounds a message id taken from the page.
	maxChatIDLen = 128
)

// Chat audit decisions.
const (
	DecisionChat     Decision = "chat"
	DecisionDenyChat Decision = "deny-chat"
)

// ChatMember is one member of a room. People are named by handle; Login is
// set only for an operator's reading. State is an agent's state, from the
// proxy's own agent records; of an agent of another instance, the word the
// broker gives (working, idle, asleep, stopped or unreachable), with Seen,
// when an unreachable one's instance was last heard from.
type ChatMember struct {
	Kind   string `json:"kind"`             // agent | user
	Name   string `json:"name,omitempty"`   // an agent's name
	Handle string `json:"handle,omitempty"` // a person's handle; "" for none
	Tier   string `json:"tier,omitempty"`   // a person's tier
	Login  string `json:"login,omitempty"`  // a person's login, for an operator only
	State  string `json:"state,omitempty"`  // an agent's state
	// Instance and InstanceName are set for an agent of another instance in
	// a shared room: its id and the name it gives itself. Read-only.
	Instance     string     `json:"instance,omitempty"`
	InstanceName string     `json:"instanceName,omitempty"`
	Seen         *time.Time `json:"seen,omitempty"`
	// NotJoined says that such an agent takes no part in the room: no-agent
	// (its instance offers none of the name) or not-joined.
	NotJoined string `json:"notJoined,omitempty"`
}

// ChatMessage is one message as the page shows it: people by handle,
// agents by name.
type ChatMessage struct {
	ID       string `json:"id"`
	Seq      uint64 `json:"seq,omitempty"`
	Kind     string `json:"kind,omitempty"` // msg | system; "" for an imported row
	FromKind string `json:"fromKind"`       // agent | user | system | remote
	From     string `json:"from,omitempty"` // an agent's name or a person's handle
	// Instance names, for a remote message, the instance its agent is of, as
	// that instance names itself.
	Instance string `json:"instance,omitempty"`
	// Person is the login of a person of that instance, for a remote message
	// a person wrote (From is then empty).
	Person string    `json:"person,omitempty"`
	Tier   string    `json:"tier,omitempty"`
	Mine   bool      `json:"mine,omitempty"` // the reading login wrote it
	To     []string  `json:"to,omitempty"`   // empty: the whole room
	Text   string    `json:"text"`
	Time   time.Time `json:"time"`
	// States is each recipient agent's delivery state, by name.
	States   map[string]string `json:"states,omitempty"`
	Imported bool              `json:"imported,omitempty"`
	// Unverified: a remote message whose instance chat.instances pins, sent
	// with a key the server gives that is not the pinned one.
	Unverified bool `json:"unverified,omitempty"`
	// Files are the message's files. PreviewsOff says that its agent has
	// closed egress, so that none of them is shown in place.
	Files       []ChatFile `json:"files,omitempty"`
	PreviewsOff bool       `json:"previewsOff,omitempty"`
	// Past: a remote message signed by a key that is no longer its
	// instance's (pin history): shown, never pushed. The page
	// is not told.
	Past bool `json:"-"`
}

// ChatRoom is one room a login may read.
type ChatRoom struct {
	ID        string       `json:"id"`
	Name      string       `json:"name"`
	Shape     string       `json:"shape"`            // direct | agents | group: a display hint, read by no access rule
	Source    string       `json:"source,omitempty"` // config | page | hub | retired; "" for a room of two
	Shared    bool         `json:"shared,omitempty"` // the room is on the central server
	Label     string       `json:"label,omitempty"`  // the name the server or the hub gives it
	CanPost   bool         `json:"canPost"`
	CanChange bool         `json:"canChange,omitempty"`
	CanClear  bool         `json:"canClear,omitempty"` // the login may clear its history
	Contacts  bool         `json:"contacts,omitempty"` // the room holds a contact
	Members   []ChatMember `json:"members"`
	Unread    int          `json:"unread,omitempty"`
	Last      *ChatMessage `json:"last,omitempty"`
	// Pending: a change of the room is not on the chat server yet; it
	// heals. Failed: the server refused the room's record
	// ("server-refused"), or holds a newer one ("server-ahead").
	Pending bool   `json:"pending,omitempty"`
	Failed  string `json:"failed,omitempty"`
	// Starts: nothing from before it is shown (the room was made, or its history cleared).
	Starts *time.Time `json:"starts,omitempty"`
}

// ChatPage is one page of a room, oldest first. Read and Unread are the
// login's own mark and count, for a member only.
type ChatPage struct {
	Messages []ChatMessage `json:"messages"`
	More     bool          `json:"more"`
	Read     string        `json:"read,omitempty"`
	Unread   int           `json:"unread,omitempty"`
}

// ChatPost is a person's post: the page's idempotency key, and WholeRoom
// to confirm "send to the whole room" after an unknown first mention.
type ChatPost struct {
	Text      string `json:"text"`
	Key       string `json:"key"`
	WholeRoom bool   `json:"wholeRoom,omitempty"`
	// Files are the ids of files the login put aside for the room.
	Files []string `json:"files,omitempty"`
}

// ChatSent answers a post: the message with its recipients and their
// states, the names that resolved to no member, and whether the key named
// a post already stored.
type ChatSent struct {
	Message    ChatMessage `json:"message"`
	Unresolved []string    `json:"unresolved,omitempty"`
	Replay     bool        `json:"replay,omitempty"`
}

// ChatEvent is a hint that a room changed: no text. Kind is the broker's
// "message", "delivery" or "read", or the proxy's own "reload" (events may
// have been missed) and "open" (a backend's sign that its stream is up).
// FromKind is who wrote the message or moved the mark: agent, user or
// system. Login is the one person a read or delivery event concerns (the
// reader, or the sender of the message); "" for none.
type ChatEvent struct {
	Kind, Room, ID, FromKind, Login string
}

// Chat event kinds.
const (
	ChatEventMessage  = "message"
	ChatEventDelivery = "delivery"
	ChatEventRead     = "read"
	ChatEventState    = "state" // an agent's state changed
	ChatEventReload   = "reload"
	ChatEventOpen     = "open"
)

// ChatError is a broker refusal: its HTTP status and its reason word, and
// on unknown_mention the room's handles. The proxy turns it into one of the
// page's fixed words (chatRefusal).
type ChatError struct {
	Status  int
	Word    string
	Handles []string
	Name    string // unknown_mention: the refused name, "" for the text's first
}

func (e *ChatError) Error() string {
	return "chat: HTTP " + strconv.Itoa(e.Status) + " " + e.Word
}

// ChatBackend is the broker's rooms, over its operator socket. login is
// always the login the gate verified; room is a room id the broker
// resolves among the rooms login may read.
type ChatBackend interface {
	// Rooms lists every room login may read.
	Rooms(ctx context.Context, login string) ([]ChatRoom, error)
	// History is a page of room as login reads it: before is a sequence
	// number (0: the newest page).
	History(ctx context.Context, login, room string, before uint64, limit int) (ChatPage, error)
	// Send posts as login. created is false for a replay of the key.
	Send(ctx context.Context, login, room string, post ChatPost) (sent ChatSent, created bool, err error)
	// MarkRead moves login's own read mark in room to id.
	MarkRead(ctx context.Context, login, room, id string) error
	// Upload puts body aside for login's next post in room, and DropUpload
	// drops one no post named. Upload closes body once nothing reads it.
	Upload(ctx context.Context, login, room, name string, body io.ReadCloser) (ChatUpload, error)
	DropUpload(ctx context.Context, login, room, id string) error
	// File is file n of a message login may read; view asks for it only if
	// it may be shown in place. The caller closes the bytes, which are f.Size
	// long.
	File(ctx context.Context, login, room, message string, n int, view bool) (f ChatFile, data io.ReadCloser, err error)
	// Events streams every room's changes. It calls each with Kind "open"
	// once the stream is up, and blocks until the stream ends.
	Events(ctx context.Context, each func(ChatEvent)) error
}

// handleRE is a name a text may mention, as the page may be shown it: a
// handle, or agent@instance for an agent of another instance.
var handleRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}(@[a-z0-9][a-z0-9-]{0,62})?$`)

// chatRefusal is the page's status and word for a backend error. Only
// fixed words leave: a ChatError's word passes only when listed for its
// status, and anything else is "unavailable".
func chatRefusal(err error) (int, string) {
	var ce *ChatError
	if !errors.As(err, &ce) {
		return http.StatusServiceUnavailable, "unavailable"
	}
	switch ce.Word {
	case "no-file", "full", "quota", "busy":
		return fileWords[ce.Word], ce.Word
	}
	switch ce.Status {
	case http.StatusBadRequest:
		switch ce.Word {
		case "bad-text", "too-long", "empty", "bad-key", "bad-id", "bad-query", "unknown_mention":
			return http.StatusBadRequest, ce.Word
		}
		return http.StatusBadRequest, "bad-request"
	case http.StatusForbidden:
		return http.StatusForbidden, "not-allowed"
	case http.StatusTooManyRequests:
		return http.StatusTooManyRequests, "rate"
	case http.StatusConflict:
		if ce.Word == "key-reused" {
			return http.StatusConflict, ce.Word
		}
		return http.StatusConflict, "conflict"
	}
	return http.StatusServiceUnavailable, "unavailable"
}

func (g *gate) answerChatJSON(w http.ResponseWriter, r *http.Request, line *AuditLine, decision Decision, status int, body any) {
	var b []byte
	if body != nil {
		var err error
		if b, err = json.Marshal(body); err != nil {
			b, status, decision = []byte(`{"error":"unavailable"}`), http.StatusServiceUnavailable, DecisionDenyChat
		}
		b = append(b, '\n')
	}
	g.answerChat(w, line, decision, status, func() {
		if b != nil {
			w.Header().Set("Content-Type", "application/json")
		}
		// Opened as a page, an inert document.
		w.Header().Set("Content-Security-Policy", "sandbox")
	}, b, r)
}

func (g *gate) refuseChat(w http.ResponseWriter, r *http.Request, line *AuditLine, status int, word string) {
	line.Reason = word
	g.answerChatJSON(w, r, line, DecisionDenyChat, status, map[string]string{"error": word})
}

// refuseBackend answers a backend error in the page's words. An unknown
// first mention carries the room's handles, each a well-formed handle, and
// first, the token the server refused (its Name, else firstMention).
func (g *gate) refuseBackend(c *call, err error) {
	g.refuseBackendPost(c, err, "")
}

// refuseBackendPost is refuseBackend for a post of text.
func (g *gate) refuseBackendPost(c *call, err error, text string) {
	status, word := chatRefusal(err)
	var ce *ChatError
	if word == "unknown_mention" && errors.As(err, &ce) {
		hs := []string{}
		for _, h := range ce.Handles {
			if handleRE.MatchString(h) && len(hs) < maxMembers {
				hs = append(hs, h)
			}
		}
		first := firstMention(text)
		if ce.Name != "" {
			first = oneLine(ce.Name, 64)
		}
		c.line.Reason = word
		g.answerChatJSON(c.w, c.r, c.line, DecisionDenyChat, status, map[string]any{"error": word, "handles": hs, "first": first})
		return
	}
	g.refuseChat(c.w, c.r, c.line, status, word)
}

// firstMention is the first mention of text by the server's own rules
// (mention.Names), the token it refused on unknown_mention, as one line of
// at most 64 characters: the page quotes it in its question and never
// parses the text itself.
func firstMention(text string) string {
	_, first := mention.Names(text)
	return oneLine(first, 64)
}

// maxMembers bounds a member or handle list the page is given.
const maxMembers = 128

// chatRoom is the call's room id, or false after a refusal: no backend, or
// a path segment that is no room id (a 404, as for an unknown path).
func (g *gate) chatRoom(c *call) (string, bool) {
	if g.cfg.Chat == nil {
		g.refuseChat(c.w, c.r, c.line, http.StatusServiceUnavailable, "unavailable")
		return "", false
	}
	room := c.params["room"]
	if !ids.ValidRoom(room) {
		g.refuseChat(c.w, c.r, c.line, http.StatusNotFound, "not-found")
		return "", false
	}
	return room, true
}

// serveRooms lists the rooms the login may read. An agent member carries
// its state; a person's login is kept for an operator only. The list also
// refreshes the login's room set for the events stream.
func (g *gate) serveRooms(c *call) {
	if g.cfg.Chat == nil {
		g.refuseChat(c.w, c.r, c.line, http.StatusServiceUnavailable, "unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(c.r.Context(), chatBackendWait)
	defer cancel()
	start := time.Now()
	if g.events != nil {
		start = g.events.now()
	}
	list, err := g.cfg.Chat.Rooms(ctx, c.login)
	if err != nil {
		g.refuseBackend(c, err)
		return
	}
	operator := g.tierFor(c.login) == config.TierOperator
	recs, recErr := g.records(ctx)
	out := make([]ChatRoom, 0, len(list))
	roomIDs := make([]string, 0, len(list))
	for _, rm := range list {
		if !ids.ValidRoom(rm.ID) {
			continue
		}
		if len(rm.Members) > maxMembers {
			rm.Members = rm.Members[:maxMembers]
		}
		for i := range rm.Members {
			m := &rm.Members[i]
			if !operator {
				m.Login = ""
			}
			if m.Instance != "" {
				continue // another instance's: no record here is its
			}
			m.State = ""
			if m.Kind == "agent" {
				rec, found := recs[m.Name]
				m.State, _ = agentState(rec, found, recErr != nil)
			}
		}
		if rm.Last != nil {
			g.hideFiles(c.login, rm.Last)
		}
		rm.Unread = min(max(rm.Unread, 0), msgstore.MaxUnread)
		out = append(out, rm)
		roomIDs = append(roomIDs, rm.ID)
	}
	if g.events != nil {
		g.events.setRooms(c.login, roomIDs, start)
	}
	n := len(out)
	c.line.Count = &n
	g.answerChatJSON(c.w, c.r, c.line, DecisionChat, http.StatusOK, map[string]any{"rooms": out})
}

// serveRoomHistory takes only before (a sequence number) and limit from
// the query.
func (g *gate) serveRoomHistory(c *call) {
	room, ok := g.chatRoom(c)
	if !ok {
		return
	}
	q := c.r.URL.Query()
	limit := 0
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > chatPageMax {
			g.refuseChat(c.w, c.r, c.line, http.StatusBadRequest, "bad-query")
			return
		}
		limit = n
	}
	var before uint64
	if s := q.Get("before"); s != "" {
		n, err := strconv.ParseUint(s, 10, 64)
		if err != nil || n == 0 {
			g.refuseChat(c.w, c.r, c.line, http.StatusBadRequest, "bad-query")
			return
		}
		before = n
	}
	ctx, cancel := context.WithTimeout(c.r.Context(), chatBackendWait)
	defer cancel()
	page, err := g.cfg.Chat.History(ctx, c.login, room, before, limit)
	if err != nil {
		g.refuseBackend(c, err)
		return
	}
	if page.Messages == nil {
		page.Messages = []ChatMessage{}
	}
	for i := range page.Messages {
		g.hideFiles(c.login, &page.Messages[i])
	}
	page.Unread = min(max(page.Unread, 0), msgstore.MaxUnread)
	n := len(page.Messages)
	c.line.Count = &n
	g.answerChatJSON(c.w, c.r, c.line, DecisionChat, http.StatusOK, page)
}

// hideFiles: a login that may not use files reads their names only.
func (g *gate) hideFiles(login string, m *ChatMessage) {
	if g.filesOnFor(login) {
		return
	}
	for i := range m.Files {
		m.Files[i].Preview = false
	}
}

// readChatBody decodes exactly one JSON object with only the fields of
// out, within limit bytes.
func readChatBody(r *http.Request, limit int64, out any) (word string, ok bool) {
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return "bad-request", false
	}
	if int64(len(body)) > limit {
		return "too-long", false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if dec.Decode(out) != nil || dec.More() {
		return "bad-request", false
	}
	return "", true
}

// serveRoomPost posts as the login. A contact's post is decided by the
// broker like anyone's; it reaches only a running agent whose session is
// fresh, and every other recipient's state is "skipped".
func (g *gate) serveRoomPost(c *call) {
	room, ok := g.chatRoom(c)
	if !ok {
		return
	}
	var in ChatPost
	if word, ok := readChatBody(c.r, chatPostLimit, &in); !ok {
		g.refuseChat(c.w, c.r, c.line, http.StatusBadRequest, word)
		return
	}
	wait := chatBackendWait
	if len(in.Files) > 0 {
		if !g.filesOnFor(c.login) {
			g.refuseFile(c, "off")
			return
		}
		if g.files.cfg.NoUploads {
			g.refuseFile(c, "uploads-off")
			return
		}
		wait = chatFilesWait
	}
	ctx, cancel := context.WithTimeout(c.r.Context(), wait)
	defer cancel()
	sent, created, err := g.cfg.Chat.Send(ctx, c.login, room, in)
	if err != nil {
		g.refuseBackendPost(c, err, in.Text)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	c.line.MessageID, c.line.Chars = truncateAudit(sent.Message.ID), len([]rune(in.Text))
	g.answerChatJSON(c.w, c.r, c.line, DecisionChat, status, sent)
}

// serveRoomRead moves the login's own read mark.
func (g *gate) serveRoomRead(c *call) {
	room, ok := g.chatRoom(c)
	if !ok {
		return
	}
	var in struct {
		ID string `json:"id"`
	}
	if word, ok := readChatBody(c.r, chatReadLimit, &in); !ok {
		g.refuseChat(c.w, c.r, c.line, http.StatusBadRequest, word)
		return
	}
	if in.ID == "" || len(in.ID) > maxChatIDLen {
		g.refuseChat(c.w, c.r, c.line, http.StatusBadRequest, "bad-id")
		return
	}
	ctx, cancel := context.WithTimeout(c.r.Context(), chatBackendWait)
	defer cancel()
	if err := g.cfg.Chat.MarkRead(ctx, c.login, room, in.ID); err != nil {
		g.refuseBackend(c, err)
		return
	}
	if g.push != nil {
		g.push.opened(c.login, room)
	}
	g.answerChatJSON(c.w, c.r, c.line, DecisionChat, http.StatusNoContent, nil)
}
