package broker

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/sentledger"
)

// The chat routes of the 0600 operator socket. The remote proxy calls them
// with the login it verified; the broker decides every one by the rooms
// table, derives the tier itself, and takes no sender, tier or recipient
// from a request. A room is named by its id, and resolved only among the
// rooms the login may read. People are named by handle in every answer:
// a login appears only in a member list read by an operator. They live
// here, not in internal/wire: wire is in the jail's import graph, and these
// routes are host-only.
const (
	PathOperatorChatRooms   = "/operator/chat/rooms"   // GET ?login
	PathOperatorChatSend    = "/operator/chat/send"    // POST
	PathOperatorChatHistory = "/operator/chat/history" // GET ?login&room&before&limit
	PathOperatorChatRead    = "/operator/chat/read"    // POST
	PathOperatorChatEvents  = "/operator/chat/events"  // GET, ndjson
	PathOperatorChatDropped = "/operator/chat/dropped" // GET, for doctor
)

// ChatDroppedResponse answers GET PathOperatorChatDropped: whether chat is
// on now, and for each room (its local key) how many messages read from the
// chat server failed acceptMessage since the broker started (plan 1.6).
//
// Breaches and LastContact are the chat client's: answers that broke the
// protocol, and the end of the last call the server answered well (doctor
// shows them for a central server, plan row 9).
type ChatDroppedResponse struct {
	On bool `json:"on"`
	// Why is the reason chat is off, when the broker knows it (a central
	// server that is down, or has not approved this instance yet).
	Why         string            `json:"why,omitempty"`
	Rooms       map[string]uint64 `json:"rooms"`
	Breaches    uint64            `json:"breaches,omitempty"`
	LastContact *time.Time        `json:"last_contact,omitempty"`
	// Shared is each shared room's feed (sharedfeed.go).
	Shared []ChatSharedStatus `json:"shared,omitempty"`
	// HubRooms is the hub rooms joined and ignored; nil with no chat.hub.
	HubRooms *ChatHubStatus `json:"hub_rooms,omitempty"`
	// OperatorRecord is the record of other instances' messages counted as
	// an operator's (sharedseen.go); nil when the shared feed does not run.
	OperatorRecord *ChatOperatorRecord `json:"operator_record,omitempty"`
	// RoomsOff is why the broker has no rooms (every room is refused): a
	// config the standing rooms refused at start. "" when it has them.
	RoomsOff string `json:"rooms_off,omitempty"`
	// RecordFailures is the standing rooms whose records are failed now
	// (FailedRooms); posts there are refused until a pass brings them in
	// line.
	RecordFailures []RecordFailure `json:"record_failures,omitempty"`
	// RecordPuts is how many record puts this run tried in the last hour,
	// of the chat server's bound (chatserver.MaxRecordWrites); the records
	// loop stops at two thirds of it so posts keep the rest.
	RecordPuts int `json:"record_puts,omitempty"`
	// Joined is each pinned owner's rooms as the last join pass saw them
	// (roomsjoin.go); Feed the rows of other instances the feed of rooms
	// on records did not deliver, by room id and why (a class unverified
	// or past, a dropped row, a rate), and Delivered those it delivered.
	Joined    []JoinedOwner                `json:"joined,omitempty"`
	Feed      map[string]map[string]uint64 `json:"feed,omitempty"`
	Delivered map[string]uint64            `json:"delivered,omitempty"`
}

// ChatOperatorRecord is the operator record's state: the ids it holds, and
// why it cannot be used (Error) or holds no more (Full). Either one means no
// message of another instance counts as an operator's now.
type ChatOperatorRecord struct {
	Entries int    `json:"entries"`
	Full    bool   `json:"full,omitempty"`
	Error   string `json:"error,omitempty"`
}

// ChatHubStatus is chat.hub on this instance: how many of the hub's rooms it
// joined, the rooms of the directory it did not join by why (rooms.HubJoin's
// words, and "cap" for one over max_rooms), and whether the directory gives
// the hub its pinned key (match, mismatch, or absent: in no room).
type ChatHubStatus struct {
	Joined  int            `json:"joined"`
	Ignored map[string]int `json:"ignored,omitempty"`
	HubKey  string         `json:"hub_key"`
}

// The words of ChatHubStatus.HubKey.
const (
	HubKeyMatch    = "match"
	HubKeyMismatch = "mismatch"
	HubKeyAbsent   = "absent"
)

// ChatSharedStatus is one shared room's feed: the messages of other
// instances delivered, those dropped (by reason: a failed signature, a
// sender the room does not allow, over a sender's rate...), when the room was
// last read, and why the server's directory could not be read, if it could
// not.
type ChatSharedStatus struct {
	Room      string            `json:"room"`
	Delivered uint64            `json:"delivered"`
	Dropped   map[string]uint64 `json:"dropped,omitempty"`
	LastPoll  *time.Time        `json:"last_poll,omitempty"`
	Member    bool              `json:"member"` // the server lists this instance as a member
	DirError  string            `json:"dir_error,omitempty"`
	// Source is where the room comes from: config, page or hub.
	Source string `json:"source,omitempty"`
	// Unlisted is the room's local agents the server does not allow for this
	// instance there: a post from or to one is refused by the server.
	Unlisted []string `json:"unlisted,omitempty"`
}

// The operator-socket routes of the live panel, the terminal, agent info,
// lifecycle and page rooms. Each checks the operator tier itself.
const (
	PathOperatorAgentsLive     = "/operator/agents/live"      // panewatch.go
	PathOperatorAgentsTerminal = "/operator/agents/terminal"  // terminal.go
	PathOperatorAgentsInfo     = "/operator/agents/info"      // operator_info.go
	PathOperatorWorkerRestart  = "/operator/worker/restart"   // operator_lifecycle.go
	PathOperatorManagerLine    = "/operator/manager/line"     // operator_lifecycle.go
	PathOperatorRoomsCreate    = "/operator/rooms/create"     // operator_rooms.go
	PathOperatorRoomsAdd       = "/operator/rooms/add"        // operator_rooms.go
	PathOperatorRoomsRemove    = "/operator/rooms/remove"     // operator_rooms.go
	PathOperatorRoomsDelete    = "/operator/rooms/delete"     // operator_rooms.go
	PathOperatorRoomsRename    = "/operator/rooms/rename"     // pagerooms.go
	PathOperatorRoomsCands     = "/operator/rooms/candidates" // operator_rooms.go
	PathOperatorRoomsInstances = "/operator/rooms/instances"  // operator_rooms.go: the server's instances, on a hub
)

// ReasonNotBuilt answers the terminal route on a backend with no web
// terminal (OrbStack, where spike S2 has not been run).
const ReasonNotBuilt = "not-built" // 501

// The refusal reasons of the chat routes, in ReasonHeader and the body's
// "reason". The proxy maps them to the page's words.
const (
	ReasonChatBadText     = msgstore.ReasonBadText // 400: an invisible or control character, or invalid UTF-8
	ReasonChatTooLong     = msgstore.ReasonTooLong // 400: over msgstore.MaxText characters
	ReasonChatEmpty       = msgstore.ReasonEmpty   // 400: empty or white space only
	ReasonChatBadKey      = "bad-key"              // 400: the idempotency key is not 1 to 64 of [A-Za-z0-9-]
	ReasonChatKeyReused   = "key-reused"           // 409: the key was used for another text in this room
	ReasonChatNotAllowed  = "not-allowed"          // 403: no such room, or the login may not do this in it
	ReasonChatUnavailable = "unavailable"          // 503: no chat server, or it is down or failed
	ReasonChatBadID       = "bad-id"               // 400: a read mark on an id the room does not hold, or before the current mark
	ReasonChatBadQuery    = "bad-query"            // 400: a malformed before or limit
	ReasonChatBadRequest  = ReasonBadRequest       // 400: a body that did not decode
	ReasonChatRate        = "rate"                 // 429: the sender's posts or bytes this hour are used up
)

// ChatSendRequest is the body of POST PathOperatorChatSend: a person's
// post. Login is the login the proxy verified; Key is the page's
// idempotency key; WholeRoom confirms "send to the whole room" after an
// unknown first mention.
type ChatSendRequest struct {
	Login     string `json:"login"`
	Room      string `json:"room"`
	Text      string `json:"text"`
	Key       string `json:"key"`
	WholeRoom bool   `json:"whole_room,omitempty"`
}

// ChatReadRequest is the body of POST PathOperatorChatRead: move login's own
// read mark in Room to ID. Only a member moves its own mark.
type ChatReadRequest struct {
	Login string `json:"login"`
	Room  string `json:"room"`
	ID    string `json:"id"`
}

// ChatMessage is a message as the routes show it: people by handle, agents
// by name, never a login.
type ChatMessage struct {
	ID       string `json:"id"`
	Seq      uint64 `json:"seq,omitempty"`
	Kind     string `json:"kind,omitempty"` // msg | system; "" for an imported row
	FromKind string `json:"from_kind"`      // agent | user | system | remote
	// Instance is, for a remote message, the name its instance gives itself:
	// that instance's own word, shown as text.
	Instance string `json:"instance,omitempty"`
	// Person is, for a remote message, the login of the person of the other
	// instance who wrote it (From is then empty); Tier "operator" says this
	// instance's own config counts that person as its operator in the room.
	Person string    `json:"person,omitempty"`
	From   string    `json:"from,omitempty"` // an agent's name or a person's handle; "" for a person with none
	Tier   string    `json:"tier,omitempty"`
	Mine   bool      `json:"mine,omitempty"` // the reading login wrote it
	To     []string  `json:"to,omitempty"`   // handles and agent names; empty: the whole room
	Text   string    `json:"text"`
	Time   time.Time `json:"time"`
	// States is each recipient agent's delivery state: the chat server's
	// record, information only.
	States   map[string]string `json:"states,omitempty"`
	Imported bool              `json:"imported,omitempty"`
	// Unverified marks a remote message whose sender instance this
	// instance's config does not vouch for: chat.instances does not pin it,
	// or the key the server gives it is not the pinned one (and it is not
	// an operator config pins, with its key, in that room).
	Unverified bool `json:"unverified,omitempty"`
}

// ChatSendResponse answers a post: the message, the names that resolved to
// no member, and whether the key named a post already stored.
type ChatSendResponse struct {
	Message    ChatMessage `json:"message"`
	Unresolved []string    `json:"unresolved,omitempty"`
	Replay     bool        `json:"replay,omitempty"`
}

// ChatRefusal is the body of a refused post.
type ChatRefusal struct {
	Reason string `json:"reason"`
	Note   string `json:"note,omitempty"`
	// Handles are the room's handles, on unknown_mention.
	Handles []string `json:"handles,omitempty"`
	// Token, on ReasonRoomConfirm, is what a resend carries to confirm
	// exactly the change the note describes.
	Token string `json:"token,omitempty"`
}

// ChatHistoryResponse is the answer of GET PathOperatorChatHistory, oldest
// first.
type ChatHistoryResponse struct {
	Messages []ChatMessage `json:"messages"`
	More     bool          `json:"more"`
	Read     string        `json:"read,omitempty"` // the login's read mark, for a member
	Unread   int           `json:"unread,omitempty"`
}

// ChatMember is one member of a room. Login is set only for an operator's
// reading.
type ChatMember struct {
	Kind   string `json:"kind"` // agent | user
	Name   string `json:"name,omitempty"`
	Handle string `json:"handle,omitempty"`
	Tier   string `json:"tier,omitempty"`
	Login  string `json:"login,omitempty"`
	// Instance and InstanceName are set for an agent of another instance in
	// a shared room: its id, and the name its card gives (its own word).
	Instance     string `json:"instance,omitempty"`
	InstanceName string `json:"instance_name,omitempty"`
}

// ChatRoom is one room a login may read.
type ChatRoom struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`             // dm | agent | room | page; for the room admin routes only
	Shape  string `json:"shape,omitempty"`  // direct | agents | group: how the page draws the room
	Source string `json:"source,omitempty"` // config | page | hub | retired; "" for a room of two
	// Shared says the room is on the central server; Label is the name the
	// server or the hub gives it, shown on pages only (its own word).
	Shared    bool         `json:"shared,omitempty"`
	Label     string       `json:"label,omitempty"`
	CanPost   bool         `json:"can_post"`
	CanChange bool         `json:"can_change,omitempty"`
	Contacts  bool         `json:"contacts,omitempty"`
	Members   []ChatMember `json:"members"`
	Unread    int          `json:"unread,omitempty"`
	Last      *ChatMessage `json:"last,omitempty"`
	// Pending says a change of this own room is written here and the chat
	// server has not taken it yet; it heals. Failed is the kind of a
	// failure that does not pass with time: FailureRefused (the server
	// refused the record) or FailureAhead (it holds a newer one).
	Pending bool   `json:"pending,omitempty"`
	Failed  string `json:"failed,omitempty"`
}

// The shapes of a room on the page: a display hint, read by no access rule.
const (
	ShapeDirect = "direct" // one agent and one person
	ShapeAgents = "agents" // agents only
	ShapeGroup  = "group"  // anything else
)

// roomShape is the shape of a room of the given kind: a room of two is
// direct, a manager room is agents, a configured or page room is a group
// (a hub's room and a retired room reach here as kind "room"); "" for a
// kind the page does not show.
func roomShape(kind string) string {
	switch kind {
	case "dm":
		return ShapeDirect
	case "agent":
		return ShapeAgents
	case "room", "page":
		return ShapeGroup
	}
	return ""
}

// ChatRoomsResponse answers GET PathOperatorChatRooms.
type ChatRoomsResponse struct {
	Rooms []ChatRoom `json:"rooms"`
}

const (
	// chatBodyLimit bounds a post: msgstore.MaxText characters of up to
	// four bytes each, JSON-escaped, fit with room to spare.
	chatBodyLimit = 256 << 10
	// chatPingDefault is the events stream's keep-alive interval.
	chatPingDefault = 20 * time.Second
)

// chatActor is the audit actor of a web chat request: the login the proxy
// verified, kept to one safe token.
func chatActor(login string) string { return "remote:" + boundedLogin(login) }

// readable is the rooms login may read: every room for an operator (rule
// 6), its own rooms for anyone else.
func (b *Broker) readable(login string) []string {
	if b.roomq().Tier(login) == rooms.TierOperator {
		// A room of another owner is an operator's to read only when its
		// record lists the login (design 1.3): an operator of this
		// instance is not one of the owner's.
		return slices.DeleteFunc(b.roomq().AllRooms(), func(k string) bool {
			return isJoinedKey(k) && !b.roomq().May(rooms.User(login), rooms.Read, k)
		})
	}
	return b.roomq().Rooms(rooms.User(login))
}

// chatRoomFor resolves a room id for login among the rooms it may read.
func (b *Broker) chatRoomFor(login, id string) (string, bool) {
	if login == "" || b.roomq().Tier(login) == "" {
		return "", false
	}
	return b.roomKey(id, b.readable(login))
}

// viewMessage is m (local form, from acceptMessage) as login reads it.
func (b *Broker) viewMessage(m msgstore.Message, login string) ChatMessage {
	v := ChatMessage{ID: m.ID, Seq: m.Seq, Kind: m.Kind, Tier: m.Tier, Text: m.Text, Time: m.Time, Imported: m.Imported}
	if b.recRooms != nil {
		if v, ok := b.viewForeign(m, v); ok {
			return v
		}
	}
	if inst, login, operator, person := sentledger.ParseRemotePersonKind(m.From); person {
		// A person of another instance: its login there, as text; the page
		// marks it only when this instance's config lists it as an operator.
		v.FromKind, v.Person, v.Instance = "remote", login, b.sharedMemberName(m.Room, inst)
		if operator {
			v.Tier = rooms.TierOperator
		}
		_, match := b.pinnedKey(m.Room, inst)
		v.Unverified = !match && !operator
		for _, t := range m.To {
			if p, ok := parseLocal(t); ok && p.Kind == rooms.KindAgent {
				v.To = append(v.To, p.Name)
			}
		}
		return v
	}
	if inst, agent, remote := sentledger.ParseRemoteKind(m.From); remote {
		// Another instance's agent: its own words for the instance (the
		// directory's), never a local party.
		v.FromKind, v.From, v.Instance = "remote", agent, b.sharedMemberName(m.Room, inst)
		_, match := b.pinnedKey(m.Room, inst)
		v.Unverified = !match
		for _, t := range m.To {
			if p, ok := parseLocal(t); ok && p.Kind == rooms.KindAgent {
				v.To = append(v.To, p.Name)
			}
		}
		return v
	}
	switch p, ok := parseLocal(m.From); {
	case !ok:
		v.FromKind = partySystem
	case p.Kind == rooms.KindAgent:
		v.FromKind, v.From = string(rooms.KindAgent), p.Name
	default:
		v.FromKind, v.From, v.Mine = string(rooms.KindUser), b.roomq().Handle(p), p == rooms.User(login)
	}
	for _, t := range m.To {
		if p, ok := parseLocal(t); ok {
			if n := b.partyName(p); n != "" {
				v.To = append(v.To, n)
			}
		}
	}
	if len(m.States) > 0 {
		v.States = map[string]string{}
		for p, st := range m.States {
			if q, ok := parseLocal(p); ok && q.Kind == rooms.KindAgent {
				v.States[q.Name] = st
			}
		}
	}
	return v
}

// partyName is how a party is named in an answer: an agent's name or a
// person's handle ("" for none).
func (b *Broker) partyName(p rooms.Party) string {
	if p.Kind == rooms.KindAgent {
		return p.Name
	}
	return b.roomq().Handle(p)
}

func writeChatRefusal(w http.ResponseWriter, r *refusal) {
	w.Header().Set(ReasonHeader, r.word)
	writeJSONStatus(w, r.status, ChatRefusal{Reason: r.word, Note: r.note, Handles: r.handles, Token: r.token})
}

func writeJSONStatus(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (b *Broker) chatUnavailable(w http.ResponseWriter, actor, what string, err error) {
	b.audit("chat", actor, "error", what+": "+err.Error())
	refuse(w, ReasonChatUnavailable, "chat is unavailable", http.StatusServiceUnavailable)
}

func (b *Broker) chatRefuseRoom(w http.ResponseWriter, actor, what string) {
	b.audit("chat", actor, "deny", what+": no such room, or not allowed in it")
	refuse(w, ReasonChatNotAllowed, "not allowed", http.StatusForbidden)
}

// handleOperatorChatSend posts a person's message (postRoom) and answers
// 201 with it, or 200 with the stored post a replayed key names.
func (b *Broker) handleOperatorChatSend(w http.ResponseWriter, r *http.Request) {
	var req ChatSendRequest
	if err := decodeBody(w, r, chatBodyLimit, &req); err != nil {
		b.audit("chat", "remote", "deny", "send: bad body")
		refuse(w, ReasonChatBadRequest, "bad request", http.StatusBadRequest)
		return
	}
	actor := chatActor(req.Login)
	if b.chatOn() != nil {
		b.chatUnavailable(w, actor, "send", errChatOff)
		return
	}
	room, ok := b.chatRoomFor(req.Login, req.Room)
	if !ok {
		b.chatRefuseRoom(w, actor, "send")
		return
	}
	res, rf := b.postRoom(r.Context(), rooms.User(req.Login), room, req.Text, req.Key, postOpts{wholeRoom: req.WholeRoom})
	if rf != nil {
		b.audit("chat", actor, "deny", "send in "+roomKind(room)+" room: "+rf.word)
		writeChatRefusal(w, rf)
		return
	}
	code := http.StatusCreated
	if res.Replay {
		code = http.StatusOK
	}
	writeJSONStatus(w, code, ChatSendResponse{Message: b.viewMessage(res.Msg, req.Login), Unresolved: res.Unresolved, Replay: res.Replay})
}

// handleOperatorChatHistory is a page of a room as login reads it
// (readRoom): a member, or an operator reading any room (rule 6).
func (b *Broker) handleOperatorChatHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	login := q.Get("login")
	actor := chatActor(login)
	if b.chatOn() != nil {
		b.chatUnavailable(w, actor, "history", errChatOff)
		return
	}
	room, ok := b.chatRoomFor(login, q.Get("room"))
	if !ok {
		b.chatRefuseRoom(w, actor, "history")
		return
	}
	limit := 0
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > chatserver.MaxPage {
			refuse(w, ReasonChatBadQuery, "bad limit", http.StatusBadRequest)
			return
		}
		limit = n
	}
	var before uint64
	if s := q.Get("before"); s != "" {
		n, err := strconv.ParseUint(s, 10, 64)
		if err != nil || n == 0 {
			refuse(w, ReasonChatBadQuery, "bad before", http.StatusBadRequest)
			return
		}
		before = n
	}
	reader := rooms.User(login)
	msgs, more, err := b.readRoomShown(r.Context(), reader, room, before, limit)
	if errors.Is(err, errNotAllowed) {
		b.chatRefuseRoom(w, actor, "history")
		return
	}
	if err != nil {
		b.chatUnavailable(w, actor, "history", err)
		return
	}
	ans := ChatHistoryResponse{Messages: make([]ChatMessage, 0, len(msgs)), More: more}
	for _, m := range msgs {
		ans.Messages = append(ans.Messages, b.viewMessage(m, login))
	}
	// Only a member has a mark and a count: an operator reading a room it
	// is not in has neither.
	if b.roomq().May(reader, rooms.Post, room) {
		id := b.roomID(room)
		if sums, err := b.chat.Summary(r.Context(), b.fullParty(reader), []string{id}); err == nil {
			if ids.ValidMessage(sums[id].Read) {
				ans.Read = sums[id].Read
			}
			ans.Unread = b.boundedUnread(r.Context(), reader, room, sums[id])
		}
	}
	writeJSON(w, ans)
}

// handleOperatorChatRead moves login's own read mark. It needs Post, so an
// operator reading a room it is not in moves no one's mark. The server's
// marks are its own records: nothing in the broker decides on them.
func (b *Broker) handleOperatorChatRead(w http.ResponseWriter, r *http.Request) {
	var req ChatReadRequest
	if err := decodeBody(w, r, smallBodyLimit, &req); err != nil {
		b.audit("chat", "remote", "deny", "read: bad body")
		refuse(w, ReasonChatBadRequest, "bad request", http.StatusBadRequest)
		return
	}
	actor := chatActor(req.Login)
	if b.chatOn() != nil {
		b.chatUnavailable(w, actor, "read", errChatOff)
		return
	}
	room, ok := b.chatRoomFor(req.Login, req.Room)
	reader := rooms.User(req.Login)
	if !ok || !b.roomq().May(reader, rooms.Post, room) {
		b.chatRefuseRoom(w, actor, "read")
		return
	}
	// A message of this instance's, or, in a shared room, another instance's
	// (the page shows them, so the mark must be able to pass them: the
	// server's own count of unread messages would otherwise never clear).
	if inst, ok := ids.MessageInstance(req.ID); !ok || inst != b.chatID.ID() && !b.othersIn(room) {
		refuse(w, ReasonChatBadID, "not a message id", http.StatusBadRequest)
		return
	}
	id := b.roomID(room)
	if b.recRooms != nil && b.recRooms.noRecord(id) {
		// A room with no record has no row (design 4.3): the mark names no
		// message, and the server is not asked about an id it does not hold.
		refuse(w, ReasonChatBadID, "no such message, or before the current mark", http.StatusBadRequest)
		return
	}
	err := b.chat.Mark(r.Context(), id, chatclient.Mark{Kind: chatserver.MarkRead, Reader: b.fullParty(reader), Upto: req.ID})
	var ce *chatclient.Error
	if errors.As(err, &ce) && ce.Status == http.StatusBadRequest {
		refuse(w, ReasonChatBadID, "no such message, or before the current mark", http.StatusBadRequest)
		return
	}
	if err != nil {
		b.chatUnavailable(w, actor, "read", err)
		return
	}
	b.publishChat(ChatEvent{Kind: "read", Room: id, ID: req.ID, FromKind: string(rooms.KindUser), Login: reader.Name})
	w.WriteHeader(http.StatusNoContent)
}

// handleOperatorChatRooms lists every room login may read, with its members
// by handle, whether it may post there, and for a member its unread count;
// last is the newest message it may read, verified.
func (b *Broker) handleOperatorChatRooms(w http.ResponseWriter, r *http.Request) {
	login := r.URL.Query().Get("login")
	actor := chatActor(login)
	if b.chatOn() != nil {
		b.chatUnavailable(w, actor, "rooms", errChatOff)
		return
	}
	tier := b.roomq().Tier(login)
	if login == "" || tier == "" {
		b.chatRefuseRoom(w, actor, "rooms")
		return
	}
	reader := rooms.User(login)
	out := ChatRoomsResponse{Rooms: []ChatRoom{}}
	var memberOf []string
	keyOf := map[string]string{}
	for _, key := range b.readable(login) {
		members, ok := b.roomq().Members(key)
		if !ok {
			continue
		}
		cr := ChatRoom{ID: b.roomID(key), Name: b.roomName(key), Kind: roomKind(key), Contacts: b.roomq().HoldsContact(key),
			CanPost: b.roomq().May(reader, rooms.Post, key), Members: []ChatMember{}}
		switch cr.Kind {
		case "room":
			cr.Source = "config"
		case "page":
			cr.Source, cr.CanChange = "page", tier == rooms.TierOperator
		case "rec":
			// A retired room (design 4.3): its operators read it; nobody
			// posts or changes it.
			cr.Kind, cr.Source = "room", "retired"
		case "hub":
			// A room of another owner: a room to the page, named by its id;
			// its label is the local name this instance's config gives the
			// owner (never the owner's words).
			cr.Kind, cr.Source, cr.Label = "room", rooms.SourceHub, b.hubRoomLabel(cr.ID)
			if b.recRooms != nil {
				if owner, ok := ids.RoomOwner(cr.ID); ok {
					cr.Label = b.recRooms.pins.name(owner)
				}
			}
		case "remote":
			// A remote/ room (design 4.5): an agent and the operators of a
			// pinned instance.
			cr.Kind = "dm"
		}
		cr.Shape = roomShape(cr.Kind)
		for _, m := range members {
			cm := ChatMember{Kind: string(m.Kind)}
			if m.Kind == rooms.KindAgent {
				cm.Name = m.Name
			} else {
				cm.Handle, cm.Tier = b.roomq().Handle(m), b.roomq().Tier(m.Name)
				if tier == rooms.TierOperator {
					cm.Login = m.Name
				}
			}
			cr.Members = append(cr.Members, cm)
		}
		if b.recRooms == nil {
			if id, shared := b.roomq().SharedID(key); shared {
				cr.Shared = true
				cr.Members = append(cr.Members, b.foreignMembers(id)...)
			}
		} else if others := b.recRooms.otherMembers(key); len(others) > 0 {
			// The other instances of the room, from its record.
			cr.Shared = true
			cr.Members = append(cr.Members, others...)
		}
		if b.recRooms != nil && b.recRooms.onRecords(cr.ID) {
			if cr.Pending, cr.Failed = b.recRooms.roomMark(cr.ID); cr.Failed != "" {
				cr.CanPost = false // every post there is refused until it is in line
			}
		}
		if cr.Source == "retired" {
			// No newest row for a retired room: one server call each, on
			// every list, for up to 256 of them. Its history reads it.
		} else if msgs, _, err := b.readRoomShown(r.Context(), reader, key, 0, 1); err == nil && len(msgs) == 1 {
			last := b.viewMessage(msgs[0], login)
			cr.Last = &last
		} else if err != nil {
			b.chatUnavailable(w, actor, "rooms", err)
			return
		}
		if cr.CanPost {
			memberOf = append(memberOf, cr.ID)
			keyOf[cr.ID] = key
		}
		out.Rooms = append(out.Rooms, cr)
	}
	unread, err := b.unread(r.Context(), reader, memberOf)
	if err != nil {
		b.chatUnavailable(w, actor, "rooms", err)
		return
	}
	for i := range out.Rooms {
		if sum, ok := unread[out.Rooms[i].ID]; ok {
			out.Rooms[i].Unread = b.boundedUnread(r.Context(), reader, keyOf[out.Rooms[i].ID], sum)
		}
	}
	writeJSON(w, out)
}

// unread is reader's summary in each room of ids, from the server (its
// own count: information only).
func (b *Broker) unread(ctx context.Context, reader rooms.Party, roomIDs []string) (map[string]chatserver.Summary, error) {
	out := map[string]chatserver.Summary{}
	for len(roomIDs) > 0 {
		n := min(len(roomIDs), chatserver.MaxSummaryRooms)
		sums, err := b.chat.Summary(ctx, b.fullParty(reader), roomIDs[:n])
		if err != nil {
			return nil, err
		}
		for id, s := range sums {
			out[id] = s
		}
		roomIDs = roomIDs[n:]
	}
	return out, nil
}

// boundedUnread is sum's unread count, for a reader the join bound holds
// (plan 3.9), or in a room with other instances, never more than the
// others' messages it may read after its read mark that are not
// unverified or past: the server counts from a mark that may be before
// the join, or from the room's start, and knows no pins. A read that fails
// counts nothing.
func (b *Broker) boundedUnread(ctx context.Context, reader rooms.Party, key string, sum chatserver.Summary) int {
	if sum.Unread == 0 {
		return sum.Unread
	}
	bounded := false
	if b.joins != nil {
		_, bounded = b.joins.joined(key, reader)
	}
	// In a room with other instances the server also counts rows whose
	// sender this instance does not pin, or pins no more: they count for
	// no one (design 1.5).
	others := b.recRooms != nil && b.othersIn(key)
	if !bounded && !others {
		return sum.Unread
	}
	msgs, _, err := b.readRoomShown(ctx, reader, key, 0, msgstore.MaxUnread+1)
	if err != nil {
		return 0
	}
	self := b.fullParty(reader)
	n := 0
	for i := len(msgs) - 1; i >= 0 && msgs[i].ID != sum.Read; i-- {
		if msgs[i].From != self && msgs[i].Tier != tierUnverified && msgs[i].Tier != tierPast {
			n++
		}
	}
	return min(n, sum.Unread)
}

// handleOperatorChatEvents streams the broker's own chat events as ndjson,
// one stream for the whole proxy. An event names a room by id and carries
// no text. The stream ends when the broker drops a slow subscriber; the
// proxy then reconnects and reads again.
func (b *Broker) handleOperatorChatEvents(w http.ResponseWriter, r *http.Request) {
	if b.chatOn() != nil {
		b.chatUnavailable(w, "remote", "events", errChatOff)
		return
	}
	rc := http.NewResponseController(w)
	events, cancel := b.chatEvents.subscribe()
	defer cancel()
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if rc.Flush() != nil {
		return
	}
	ping := time.NewTicker(cmpDuration(b.chatPing, chatPingDefault))
	defer ping.Stop()
	enc := json.NewEncoder(w)
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ping.C:
			if _, err := w.Write([]byte(`{"kind":"ping"}` + "\n")); err != nil || rc.Flush() != nil {
				return
			}
		case e, open := <-events:
			if !open {
				return
			}
			if enc.Encode(e) != nil || rc.Flush() != nil {
				return
			}
		}
	}
}

func cmpDuration(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// handleOperatorChatDropped is doctor's view of the chat: on or off, and
// the drop counts. It names rooms by their local key; it is read by the
// operator's own CLI on the operator socket.
func (b *Broker) handleOperatorChatDropped(w http.ResponseWriter, _ *http.Request) {
	out := ChatDroppedResponse{On: b.chatOn() == nil, Rooms: map[string]uint64{}}
	if !out.On && b.chatWhy != nil {
		out.Why = b.chatWhy()
	}
	if sc, ok := b.chat.(interface{ Stats() chatclient.Stats }); ok {
		st := sc.Stats()
		out.Breaches = st.Breaches
		if !st.LastContact.IsZero() {
			out.LastContact = &st.LastContact
		}
	}
	out.Shared = b.sharedStatus()
	out.HubRooms = b.hubStatus()
	if b.runsSharedFeed() || b.recRooms != nil && len(b.recRooms.pins.all()) > 0 {
		out.OperatorRecord = b.operatorRecordStatus()
	}
	if b.recRooms != nil {
		out.Joined = b.JoinedRooms()
		f := &b.shared
		f.mu.Lock()
		for id, by := range f.dropped {
			if out.Feed == nil {
				out.Feed = map[string]map[string]uint64{}
			}
			out.Feed[id] = maps.Clone(by)
		}
		out.Delivered = maps.Clone(f.delivered)
		f.mu.Unlock()
	}
	out.RoomsOff, out.RecordFailures, out.RecordPuts = b.roomsOff, b.FailedRooms(), b.PutsThisHour()
	var keys []string
	if b.rooms != nil && b.chatID != nil {
		keys = b.roomq().AllRooms()
	}
	for id, n := range b.dropped.all() {
		name := id
		if b.chatID != nil {
			if k, ok := b.roomKey(id, keys); ok {
				name = k
			}
		}
		out.Rooms[name] = n
	}
	writeJSON(w, out)
}
