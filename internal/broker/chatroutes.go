package broker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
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
	On          bool              `json:"on"`
	Rooms       map[string]uint64 `json:"rooms"`
	Breaches    uint64            `json:"breaches,omitempty"`
	LastContact *time.Time        `json:"last_contact,omitempty"`
}

// The operator-socket routes of later stage 4 packages. Each answers 501
// until its package lands (plan 9.2).
const (
	PathOperatorAgentsLive     = "/operator/agents/live"      // package 8: panewatch.go
	PathOperatorAgentsTerminal = "/operator/agents/terminal"  // package 9
	PathOperatorAgentsInfo     = "/operator/agents/info"      // package 10
	PathOperatorWorkerRestart  = "/operator/worker/restart"   // package 10
	PathOperatorRoomsCreate    = "/operator/rooms/create"     // package 14
	PathOperatorRoomsAdd       = "/operator/rooms/add"        // package 14
	PathOperatorRoomsRemove    = "/operator/rooms/remove"     // package 14
	PathOperatorRoomsDelete    = "/operator/rooms/delete"     // package 14
	PathOperatorRoomsCands     = "/operator/rooms/candidates" // package 14
)

// ReasonNotBuilt answers a route whose package has not landed.
const ReasonNotBuilt = "not-built" // 501

// laterRoutes are the routes of later packages, with their methods.
var laterRoutes = []string{
	"POST " + PathOperatorAgentsTerminal, "GET " + PathOperatorAgentsInfo,
	"POST " + PathOperatorWorkerRestart, "POST " + PathOperatorRoomsCreate, "POST " + PathOperatorRoomsAdd,
	"POST " + PathOperatorRoomsRemove, "POST " + PathOperatorRoomsDelete, "GET " + PathOperatorRoomsCands,
}

func handleNotBuilt(w http.ResponseWriter, _ *http.Request) {
	refuse(w, ReasonNotBuilt, "not built yet", http.StatusNotImplemented)
}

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
	ID       string    `json:"id"`
	Seq      uint64    `json:"seq,omitempty"`
	Kind     string    `json:"kind,omitempty"` // msg | system; "" for an imported row
	FromKind string    `json:"from_kind"`      // agent | user | system
	From     string    `json:"from,omitempty"` // an agent's name or a person's handle; "" for a person with none
	Tier     string    `json:"tier,omitempty"`
	Mine     bool      `json:"mine,omitempty"` // the reading login wrote it
	To       []string  `json:"to,omitempty"`   // handles and agent names; empty: the whole room
	Text     string    `json:"text"`
	Time     time.Time `json:"time"`
	// States is each recipient agent's delivery state: the chat server's
	// record, information only.
	States   map[string]string `json:"states,omitempty"`
	Imported bool              `json:"imported,omitempty"`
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
}

// ChatRoom is one room a login may read.
type ChatRoom struct {
	ID        string       `json:"id"`
	Name      string       `json:"name"`
	Kind      string       `json:"kind"`             // dm | agent | room | page
	Source    string       `json:"source,omitempty"` // config | page; "" for a room of two
	CanPost   bool         `json:"can_post"`
	CanChange bool         `json:"can_change,omitempty"`
	Contacts  bool         `json:"contacts,omitempty"`
	Members   []ChatMember `json:"members"`
	Unread    int          `json:"unread,omitempty"`
	Last      *ChatMessage `json:"last,omitempty"`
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
	if b.rooms.Tier(login) == rooms.TierOperator {
		return b.rooms.AllRooms()
	}
	return b.rooms.Rooms(rooms.User(login))
}

// chatRoomFor resolves a room id for login among the rooms it may read.
func (b *Broker) chatRoomFor(login, id string) (string, bool) {
	if login == "" || b.rooms.Tier(login) == "" {
		return "", false
	}
	return b.roomKey(id, b.readable(login))
}

// viewMessage is m (local form, from acceptMessage) as login reads it.
func (b *Broker) viewMessage(m msgstore.Message, login string) ChatMessage {
	v := ChatMessage{ID: m.ID, Seq: m.Seq, Kind: m.Kind, Tier: m.Tier, Text: m.Text, Time: m.Time, Imported: m.Imported}
	switch p, ok := parseLocal(m.From); {
	case !ok:
		v.FromKind = partySystem
	case p.Kind == rooms.KindAgent:
		v.FromKind, v.From = string(rooms.KindAgent), p.Name
	default:
		v.FromKind, v.From, v.Mine = string(rooms.KindUser), b.rooms.Handle(p), p == rooms.User(login)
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
	return b.rooms.Handle(p)
}

func writeChatRefusal(w http.ResponseWriter, r *refusal) {
	w.Header().Set(ReasonHeader, r.word)
	writeJSONStatus(w, r.status, ChatRefusal{Reason: r.word, Note: r.note, Handles: r.handles})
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
	msgs, more, err := b.readRoom(r.Context(), reader, room, before, limit)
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
	if b.rooms.May(reader, rooms.Post, room) {
		id := b.roomID(room)
		if sums, err := b.chat.Summary(r.Context(), b.fullParty(reader), []string{id}); err == nil {
			if ids.ValidMessage(sums[id].Read) {
				ans.Read = sums[id].Read
			}
			ans.Unread = b.boundUnread(r.Context(), reader, room, sums[id].Unread)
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
	if !ok || !b.rooms.May(reader, rooms.Post, room) {
		b.chatRefuseRoom(w, actor, "read")
		return
	}
	if inst, ok := ids.MessageInstance(req.ID); !ok || inst != b.chatID.ID() {
		refuse(w, ReasonChatBadID, "not a message id", http.StatusBadRequest)
		return
	}
	id := b.roomID(room)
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
	tier := b.rooms.Tier(login)
	if login == "" || tier == "" {
		b.chatRefuseRoom(w, actor, "rooms")
		return
	}
	reader := rooms.User(login)
	out := ChatRoomsResponse{Rooms: []ChatRoom{}}
	var memberOf []string
	keyOf := map[string]string{} // room id -> key, for the join bound
	for _, key := range b.readable(login) {
		members, ok := b.rooms.Members(key)
		if !ok {
			continue
		}
		cr := ChatRoom{ID: b.roomID(key), Name: roomName(key), Kind: roomKind(key), Contacts: b.rooms.HoldsContact(key),
			CanPost: b.rooms.May(reader, rooms.Post, key), Members: []ChatMember{}}
		switch cr.Kind {
		case "room":
			cr.Source = "config"
		case "page":
			cr.Source, cr.CanChange = "page", tier == rooms.TierOperator
		}
		for _, m := range members {
			cm := ChatMember{Kind: string(m.Kind)}
			if m.Kind == rooms.KindAgent {
				cm.Name = m.Name
			} else {
				cm.Handle, cm.Tier = b.rooms.Handle(m), b.rooms.Tier(m.Name)
				if tier == rooms.TierOperator {
					cm.Login = m.Name
				}
			}
			cr.Members = append(cr.Members, cm)
		}
		if msgs, _, err := b.readRoom(r.Context(), reader, key, 0, 1); err == nil && len(msgs) == 1 {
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
		id := out.Rooms[i].ID
		out.Rooms[i].Unread = b.boundUnread(r.Context(), reader, keyOf[id], unread[id])
	}
	writeJSON(w, out)
}

// boundUnread caps n, the server's unread count of reader in room, at
// what others said since reader joined, for a reader the join bound holds
// (readRoom): a count past its mark could include messages from before the
// join, which it may not read. A page that reaches the join counts them;
// a longer run since the join leaves n. A failed read leaves n too.
func (b *Broker) boundUnread(ctx context.Context, reader rooms.Party, room string, n int) int {
	if n <= 0 || b.joins == nil || room == "" {
		return n
	}
	if _, bound := b.joins.joined(room, reader); !bound {
		return n
	}
	msgs, more, err := b.readRoom(ctx, reader, room, 0, chatserver.MaxPage)
	if err != nil || more {
		return n
	}
	self, others := b.fullParty(reader), 0
	for _, m := range msgs {
		if m.From != self && !m.Imported {
			others++
		}
	}
	return min(n, others)
}

// unread is reader's unread count in each room of ids, from the server's
// summary (its own count: information only).
func (b *Broker) unread(ctx context.Context, reader rooms.Party, roomIDs []string) (map[string]int, error) {
	out := map[string]int{}
	for len(roomIDs) > 0 {
		n := min(len(roomIDs), chatserver.MaxSummaryRooms)
		sums, err := b.chat.Summary(ctx, b.fullParty(reader), roomIDs[:n])
		if err != nil {
			return nil, err
		}
		for id, s := range sums {
			out[id] = s.Unread
		}
		roomIDs = roomIDs[n:]
	}
	return out, nil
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
	if sc, ok := b.chat.(interface{ Stats() chatclient.Stats }); ok {
		st := sc.Stats()
		out.Breaches = st.Breaches
		if !st.LastContact.IsZero() {
			out.LastContact = &st.LastContact
		}
	}
	var keys []string
	if b.rooms != nil && b.chatID != nil {
		keys = b.rooms.AllRooms()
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
