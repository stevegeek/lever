package broker

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/sentledger"
)

// The web chat routes of the 0600 operator socket. The remote proxy calls
// them with the login it verified; the broker decides every one by the
// rooms table (chatRoom), derives the tier itself, and takes no room, tier,
// id or sender from a request. They live here, not in internal/wire: wire is
// in the jail's import graph, and these routes are host-only.
const (
	PathOperatorChatSend    = "/operator/chat/send"    // POST
	PathOperatorChatHistory = "/operator/chat/history" // GET ?reader&login&agent&before&limit
	PathOperatorChatRead    = "/operator/chat/read"    // POST
	PathOperatorChatSummary = "/operator/chat/summary" // GET ?login
	PathOperatorChatEvents  = "/operator/chat/events"  // GET, ndjson
	PathOperatorChatImport  = "/operator/chat/import"  // GET ?login, POST
)

// The refusal reasons of the chat routes, in ReasonHeader. The proxy maps
// them to the page's words.
const (
	ReasonChatBadText     = "bad-text"       // 400: a control or hidden character, or invalid UTF-8
	ReasonChatTooLong     = "too-long"       // 400: over msgstore.MaxText characters
	ReasonChatEmpty       = "empty"          // 400: empty or white space only
	ReasonChatBadKey      = "bad-key"        // 400: the idempotency key is not 1 to 64 of [A-Za-z0-9-]
	ReasonChatKeyReused   = "key-reused"     // 409: the key was used for another text in this room
	ReasonChatNotAllowed  = "not-allowed"    // 403: no such room, or the login may not do this in it
	ReasonChatUnavailable = "unavailable"    // 503: no store or no sent ledger, or one cannot be used
	ReasonChatImported    = "imported"       // 409: the room is already imported
	ReasonChatBadID       = "bad-id"         // 400: a read mark on an id the room does not hold, or before the current mark
	ReasonChatBadQuery    = "bad-query"      // 400: a malformed before or limit
	ReasonChatNoImport    = "import-off"     // 403: a contact with agent messages on gets no import
	ReasonChatBadImport   = "bad-import"     // 400: the import body did not decode
	ReasonChatBadRequest  = ReasonBadRequest // 400: a body that did not decode
	ReasonChatRate        = "rate"           // 429: the login's posts or bytes this hour are used up
	ReasonChatBusy        = "busy"           // 429: the login's share of the agent's delivery queue is full
)

// ChatSendRequest is the body of POST PathOperatorChatSend: a person's post.
// Login is the login the proxy verified; Key is the page's idempotency key.
type ChatSendRequest struct {
	Login string `json:"login"`
	Agent string `json:"agent"`
	Text  string `json:"text"`
	Key   string `json:"key"`
}

// ChatHistoryResponse is the answer of GET PathOperatorChatHistory.
type ChatHistoryResponse struct {
	Messages []msgstore.Message `json:"messages"`
	More     bool               `json:"more"`
	Read     string             `json:"read,omitempty"` // the read mark of `login`
	// Unread is the ids of Messages that `login` has not read: from the
	// agent, after its mark, not imported.
	Unread []string `json:"unread,omitempty"`
}

// ChatReadRequest is the body of POST PathOperatorChatRead: move login's
// read mark in its room with Agent to ID. Reader, when set, is who asks; a
// reader other than login is refused, so an operator viewing a contact's
// room can never move the contact's mark.
type ChatReadRequest struct {
	Login  string `json:"login"`
	Agent  string `json:"agent"`
	ID     string `json:"id"`
	Reader string `json:"reader,omitempty"`
}

// ChatAgentSummary is one room of a login in the summary.
type ChatAgentSummary struct {
	Unread    int             `json:"unread"`
	LastOther *msgstore.Stamp `json:"last_other,omitempty"`
}

// ChatSummaryResponse is the answer of GET PathOperatorChatSummary.
type ChatSummaryResponse struct {
	Agents map[string]ChatAgentSummary `json:"agents"` // exactly the login's dm rooms
}

// ChatEvent is one line of the events stream. It carries no text: the
// proxy uses it as a hint to read again, so a fan-out bug leaks a name at
// most.
type ChatEvent struct {
	Kind  string `json:"kind"`
	Room  string `json:"room"`
	Login string `json:"login"`
	Agent string `json:"agent"`
	ID    string `json:"id"`
	From  string `json:"from,omitempty"`
}

// ChatImportRequest is the body of POST PathOperatorChatImport: old hub
// history of one room.
type ChatImportRequest struct {
	Login    string             `json:"login"`
	Agent    string             `json:"agent"`
	Messages []msgstore.Message `json:"messages"` // from (user or agent), text, time only are read
}

// ChatImportedResponse is the answer of GET PathOperatorChatImport: the
// agents whose room with the login is imported.
type ChatImportedResponse struct {
	Agents []string `json:"agents"`
}

const (
	// chatBodyLimit bounds a post: msgstore.MaxText characters of up to
	// four bytes each, JSON-escaped, fit with room to spare.
	chatBodyLimit = 256 << 10
	// chatImportBodyLimit bounds an import: the proxy sends at most 4 MiB
	// of rows; JSON escaping may double that.
	chatImportBodyLimit = 8 << 20
	// chatImportRows is the most rows one import keeps, the newest.
	chatImportRows = 2000
	// chatPingDefault is the events stream's keep-alive interval.
	chatPingDefault = 20 * time.Second
)

// chatStore opens the message store on first use and again after a
// failure, so a directory fixed while the broker runs is picked up.
type chatStore struct {
	dir string // "" = off: the state directory is inside the tree
	// started is when this broker began; the first open marks failed every
	// post an earlier broker left pending before it (msgstore.FailPending).
	started time.Time
	// swept reports each sweep's result, for the audit; nil for none.
	swept func(n int, err error)

	mu    sync.Mutex
	store *msgstore.Store
	// sweptOK is set once a sweep finished without an error; until then
	// get sweeps again, at most once per sweepRetry.
	sweptOK   bool
	lastSweep time.Time
}

// sweepRetry is how often get sweeps again after a sweep that failed.
const sweepRetry = time.Minute

var errStoreOff = errors.New("the message store is off: the state directory is inside the tree")

func (s *chatStore) get() (*msgstore.Store, error) {
	if s == nil || s.dir == "" {
		return nil, errStoreOff
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.store == nil {
		st, err := msgstore.Open(s.dir)
		if err != nil {
			return nil, err
		}
		s.store = st
	}
	if !s.started.IsZero() && !s.sweptOK && (s.lastSweep.IsZero() || time.Since(s.lastSweep) >= sweepRetry) {
		// The delivery queue is in memory: a post left pending by an
		// earlier broker will never be delivered, so the page must show it
		// as not delivered, and a replay of its key answers with the
		// failed record. A sweep that failed somewhere is tried again.
		s.lastSweep = time.Now()
		n, err := s.store.FailPending(s.started)
		s.sweptOK = err == nil
		if s.swept != nil {
			s.swept(n, err)
		}
	}
	return s.store, nil
}

// chatActor is the audit actor of a web chat request: the login the proxy
// verified, kept to one safe token.
func chatActor(login string) string { return "remote:" + boundedLogin(login) }

// chatRoom is the only place the web routes turn a login and an agent into
// a room, and it always asks the rooms table. reader is who acts: "" means
// login itself. The agent must be named by its slug and be one the broker
// can route to (identity), so a room is never answered for a name that is
// only an alias. cn and slug are the agent's certificate CN and slug.
func (b *Broker) chatRoom(login, agent string, reader string, act rooms.Action) (room, cn, slug string, ok bool) {
	if login == "" || agent == "" {
		return "", "", "", false
	}
	cn, slug, _, known := b.identity(agent)
	if !known || slug != agent {
		return "", "", "", false
	}
	room = rooms.DM(slug, login)
	// DM lowercases the login; ParseDM accepts only a well-formed id, so a
	// login with a space or comma names no room.
	if a, _, ok := rooms.ParseDM(room); !ok || a != slug {
		return "", "", "", false
	}
	who := login
	if reader != "" {
		who = reader
	}
	if !b.rooms.May(rooms.User(who), act, room) {
		return "", "", "", false
	}
	return room, cn, slug, true
}

// chatAgents lists the agents login shares a dm: room with, sorted: the
// rooms the summary and the import list answer for, each through chatRoom.
func (b *Broker) chatAgents(login string) []string {
	var out []string
	for _, p := range b.rooms.Peers(rooms.User(login)) {
		if p.Kind != rooms.KindAgent {
			continue
		}
		if _, _, _, ok := b.chatRoom(login, p.Name, "", rooms.Post); ok {
			out = append(out, p.Name)
		}
	}
	slices.Sort(out)
	return out
}

// chatStoreOr503 is the store, or a 503 written.
func (b *Broker) chatStoreOr503(w http.ResponseWriter, actor, what string) (*msgstore.Store, bool) {
	st, err := b.store.get()
	if err != nil {
		b.audit("chat", actor, "error", what+": "+err.Error())
		refuse(w, ReasonChatUnavailable, "web chat is unavailable", http.StatusServiceUnavailable)
		return nil, false
	}
	return st, true
}

func (b *Broker) chatRefuseRoom(w http.ResponseWriter, actor, what string) {
	b.audit("chat", actor, "deny", what+": no such room, or not allowed in it")
	refuse(w, ReasonChatNotAllowed, "not allowed", http.StatusForbidden)
}

// roomLock is the mutex of one room: it keeps a send's idempotency check,
// its record and its place in the delivery queue together. Rooms are
// bounded by config, so the map is too. A key "agent:<slug>" (never a room
// id) is that agent's lock for contacts' posts.
func (b *Broker) roomLock(room string) *sync.Mutex {
	m, _ := b.chatLocks.LoadOrStore(room, &sync.Mutex{})
	return m.(*sync.Mutex)
}

// textReason is the refusal word for text msgstore.CheckText refuses.
func textReason(text string) string {
	switch {
	case !utf8.ValidString(text):
		return ReasonChatBadText
	case strings.TrimSpace(text) == "":
		return ReasonChatEmpty
	case utf8.RuneCountInString(text) > msgstore.MaxText:
		return ReasonChatTooLong
	}
	return ReasonChatBadText
}

// handleOperatorChatSend records a person's post, answers, and only then
// delivers it (plan 2.3, the T2030 fix). In order: the room (403), the text
// and key (400), a replay by key (200 with the first record, or 409 for
// other text), the agent's phase (409, nothing stored), the login's share of
// the agent's queue and its hourly budget (429, nothing stored), the
// sent-ledger record, the store, the answer (201), and the delivery through
// the agent's queue under the broker's own context. Nothing the request says reaches
// the ledger kind but the login, and the tier is the rooms table's.
func (b *Broker) handleOperatorChatSend(w http.ResponseWriter, r *http.Request) {
	var req ChatSendRequest
	if err := decodeBody(w, r, chatBodyLimit, &req); err != nil {
		b.audit("chat", "remote", "deny", "send: bad body")
		refuse(w, ReasonChatBadRequest, "bad request", http.StatusBadRequest)
		return
	}
	actor := chatActor(req.Login)
	st, ok := b.chatStoreOr503(w, actor, "send")
	if !ok {
		return
	}
	room, cn, slug, ok := b.chatRoom(req.Login, req.Agent, "", rooms.Post)
	if !ok {
		b.chatRefuseRoom(w, actor, "send->"+boundedLogin(req.Agent))
		return
	}
	login := rooms.User(req.Login).Name
	tier := b.rooms.Tier(login)
	if err := msgstore.CheckText(req.Text, msgstore.MaxText); err != nil {
		reason := textReason(req.Text)
		b.audit("chat", actor, "deny", "send->"+slug+": "+reason)
		refuse(w, reason, "the text is refused: "+reason, http.StatusBadRequest)
		return
	}
	if !msgstore.ValidKey(req.Key) {
		b.audit("chat", actor, "deny", "send->"+slug+": bad key")
		refuse(w, ReasonChatBadKey, "the key is not 1 to 64 of [A-Za-z0-9-]", http.StatusBadRequest)
		return
	}
	mu := b.roomLock(room)
	mu.Lock()
	defer mu.Unlock()
	if prev, found, err := st.ByKey(room, req.Key); err != nil {
		b.audit("chat", actor, "error", "send->"+slug+": "+err.Error())
		refuse(w, ReasonChatUnavailable, "web chat is unavailable", http.StatusServiceUnavailable)
		return
	} else if found {
		if prev.Text != req.Text {
			b.audit("chat", actor, "deny", "send->"+slug+": key reused", "id", prev.ID)
			refuse(w, ReasonChatKeyReused, "the key was used for another text", http.StatusConflict)
			return
		}
		b.audit("chat", actor, "allow", "send->"+slug+": replay", "id", prev.ID)
		writeJSONStatus(w, http.StatusOK, prev)
		return
	}
	if b.runtime == nil {
		b.audit("chat", actor, "error", "send->"+slug+": runtime not wired")
		refuse(w, ReasonChatUnavailable, "web chat is unavailable", http.StatusServiceUnavailable)
		return
	}
	if refusal, reason, phase := b.notRunningCheck(r.Context(), actor, slug, cn == b.manager); refusal != "" {
		b.audit("chat", actor, "deny", "send->"+slug+": "+refusal)
		refusePhase(w, reason, phase, refusal, http.StatusConflict)
		return
	}
	// Only a post that will be recorded counts: a replay, a refusal and a
	// post to an agent that is not running are free.
	from := rooms.User(login).String()
	if tier != rooms.TierOperator {
		// Contacts' posts to one agent are taken one at a time from here
		// to the queue, so two contacts cannot both pass the contacts'
		// share (each holds only its own room's lock). Operators never
		// wait on it. Lock order: the room's, then the agent's.
		al := b.roomLock("agent:" + slug)
		al.Lock()
		defer al.Unlock()
	}
	if why := b.webQueue.full(slug, from, tier); why != "" {
		b.audit("chat", actor, "deny", "send->"+slug+": "+why)
		refuse(w, ReasonChatBusy, "the agent has too many of your posts waiting; try again shortly", http.StatusTooManyRequests)
		return
	}
	if uses, bytes := webPostLimits(tier); !b.webPosts.take(from, time.Now(), jsonSize(req.Text), uses, bytes) {
		b.audit("chat", actor, "deny", "send->"+slug+": hourly post budget")
		refuse(w, ReasonChatRate, "too many posts this hour", http.StatusTooManyRequests)
		return
	}
	kind := sentledger.WebKind(tier, login)
	e, err := b.beginSend(cn, slug, kind, func(ref string) string {
		return markedBody(fmt.Sprintf(webChatMarkerFormat, login, tier), ref, req.Text)
	})
	if err != nil {
		// Nothing is stored or sent: a post that cannot be recorded could
		// never verify.
		refuse(w, ReasonChatUnavailable, "the post cannot be recorded", http.StatusServiceUnavailable)
		return
	}
	m, err := st.Add(msgstore.Message{ID: e.ID, Room: room, From: rooms.User(login).String(), Text: req.Text, Tier: tier, Key: req.Key})
	if err != nil {
		// The ledger holds a ref no agent was ever shown; it verifies
		// nothing on its own.
		b.audit("chat", actor, "error", "send->"+slug+" "+e.ID+": store: "+err.Error())
		if errors.Is(err, msgstore.ErrKeyReused) {
			refuse(w, ReasonChatKeyReused, "the key was used for another text", http.StatusConflict)
			return
		}
		refuse(w, ReasonChatUnavailable, "the post cannot be stored", http.StatusServiceUnavailable)
		return
	}
	b.audit("chat", actor, "allow", "send->"+slug, "id", m.ID, "chars", utf8.RuneCountInString(m.Text), "tier", tier)
	writeJSONStatus(w, http.StatusCreated, m)
	// Under the room lock, so posts of one room queue in the order stored.
	b.deliverWeb(m, e, slug)
}

func writeJSONStatus(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// handleOperatorChatHistory is a page of login's room with agent, read by
// reader: the login itself (Post: a member), or an operator reading a
// contact's room (Read, which only an operator holds for a room it is not
// in).
func (b *Broker) handleOperatorChatHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	login, agent, reader := q.Get("login"), q.Get("agent"), q.Get("reader")
	actor := chatActor(login)
	act := rooms.Post
	if reader == "" {
		reader = login
	}
	if rooms.User(reader) != rooms.User(login) {
		act = rooms.Read
		actor = chatActor(reader) + " for " + boundedLogin(login)
	}
	st, ok := b.chatStoreOr503(w, actor, "history")
	if !ok {
		return
	}
	room, _, slug, ok := b.chatRoom(login, agent, reader, act)
	if !ok {
		b.chatRefuseRoom(w, actor, "history "+boundedLogin(agent))
		return
	}
	limit := 0
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			refuse(w, ReasonChatBadQuery, "bad limit", http.StatusBadRequest)
			return
		}
		limit = n
	}
	before := q.Get("before")
	if before != "" && !msgstore.ValidID(before) {
		refuse(w, ReasonChatBadQuery, "bad before", http.StatusBadRequest)
		return
	}
	msgs, more, err := st.History(room, before, limit)
	if err != nil {
		b.audit("chat", actor, "error", "history "+slug+": "+err.Error())
		refuse(w, ReasonChatUnavailable, "web chat is unavailable", http.StatusServiceUnavailable)
		return
	}
	sum, err := st.Summary(room, rooms.User(login).String())
	if err != nil {
		b.audit("chat", actor, "error", "history "+slug+": "+err.Error())
		refuse(w, ReasonChatUnavailable, "web chat is unavailable", http.StatusServiceUnavailable)
		return
	}
	ids := make([]string, len(msgs))
	for i, m := range msgs {
		ids[i] = m.ID
	}
	unread, err := st.Unread(room, rooms.User(login).String(), ids)
	if err != nil {
		b.audit("chat", actor, "error", "history "+slug+": "+err.Error())
		refuse(w, ReasonChatUnavailable, "web chat is unavailable", http.StatusServiceUnavailable)
		return
	}
	ans := ChatHistoryResponse{Messages: msgs, More: more, Read: sum.Read}
	for _, id := range ids {
		if unread[id] {
			ans.Unread = append(ans.Unread, id)
		}
	}
	if ans.Messages == nil {
		ans.Messages = []msgstore.Message{}
	}
	writeJSON(w, ans)
}

// handleOperatorChatRead moves login's own read mark. It needs Post, so an
// operator reading a contact's room cannot move the contact's mark.
func (b *Broker) handleOperatorChatRead(w http.ResponseWriter, r *http.Request) {
	var req ChatReadRequest
	if err := decodeBody(w, r, smallBodyLimit, &req); err != nil {
		b.audit("chat", "remote", "deny", "read: bad body")
		refuse(w, ReasonChatBadRequest, "bad request", http.StatusBadRequest)
		return
	}
	actor := chatActor(req.Login)
	st, ok := b.chatStoreOr503(w, actor, "read")
	if !ok {
		return
	}
	room, _, slug, ok := b.chatRoom(req.Login, req.Agent, req.Reader, rooms.Post)
	if ok && req.Reader != "" && rooms.User(req.Reader) != rooms.User(req.Login) {
		// Post in a room is a member's right, and a dm: room has one
		// person: a different reader passing May would be a table bug.
		ok = false
	}
	if !ok {
		b.chatRefuseRoom(w, actor, "read "+boundedLogin(req.Agent))
		return
	}
	if err := st.MarkRead(room, rooms.User(req.Login).String(), req.ID); err != nil {
		if errors.Is(err, msgstore.ErrInvalid) {
			refuse(w, ReasonChatBadID, "no such message, or before the current mark", http.StatusBadRequest)
			return
		}
		b.audit("chat", actor, "error", "read "+slug+": "+err.Error())
		refuse(w, ReasonChatUnavailable, "web chat is unavailable", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleOperatorChatSummary answers for exactly the rooms login may post
// in. A store fault fails the whole answer, so the proxy marks no agent
// messageable rather than some.
func (b *Broker) handleOperatorChatSummary(w http.ResponseWriter, r *http.Request) {
	login := r.URL.Query().Get("login")
	actor := chatActor(login)
	st, ok := b.chatStoreOr503(w, actor, "summary")
	if !ok {
		return
	}
	out := ChatSummaryResponse{Agents: map[string]ChatAgentSummary{}}
	reader := rooms.User(login).String()
	for _, agent := range b.chatAgents(login) {
		sum, err := st.Summary(rooms.DM(agent, login), reader)
		if err != nil {
			b.audit("chat", actor, "error", "summary "+agent+": "+err.Error())
			refuse(w, ReasonChatUnavailable, "web chat is unavailable", http.StatusServiceUnavailable)
			return
		}
		out.Agents[agent] = ChatAgentSummary{Unread: sum.Unread, LastOther: sum.LastOther}
	}
	writeJSON(w, out)
}

// handleOperatorChatEvents streams every room's changes as ndjson, one
// stream for the whole proxy. An event is written only for a dm: room that
// exists now, with its login and agent from the id, and never with text.
// The stream ends when the store drops a slow subscriber; the proxy then
// reconnects and reads again.
func (b *Broker) handleOperatorChatEvents(w http.ResponseWriter, r *http.Request) {
	st, ok := b.chatStoreOr503(w, "remote", "events")
	if !ok {
		return
	}
	rc := http.NewResponseController(w)
	events, cancel := st.Subscribe()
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
			ev, ok := b.chatEvent(e)
			if !ok {
				continue
			}
			if enc.Encode(ev) != nil || rc.Flush() != nil {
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

// chatEvent names the room's login and agent, or drops an event whose room
// is not a dm: room that exists now.
func (b *Broker) chatEvent(e msgstore.Event) (ChatEvent, bool) {
	agent, login, ok := rooms.ParseDM(e.Room)
	if !ok || !b.rooms.May(rooms.User(login), rooms.Post, e.Room) {
		return ChatEvent{}, false
	}
	return ChatEvent{Kind: e.Kind, Room: e.Room, Login: login, Agent: agent, ID: e.ID, From: e.From}, true
}

// importAllowed refuses a contact's import while agent messages are on:
// its hub history holds agent rows the old fence never showed it (plan
// 2.6). The proxy skips such a login too; this keeps the broker closed if
// it does not.
func (b *Broker) importAllowed(login string) bool {
	return !(b.agentMsgs.Enabled && b.rooms.Tier(login) == rooms.TierContact)
}

// handleOperatorChatImported lists the agents whose room with login holds
// an import.
func (b *Broker) handleOperatorChatImported(w http.ResponseWriter, r *http.Request) {
	login := r.URL.Query().Get("login")
	actor := chatActor(login)
	st, ok := b.chatStoreOr503(w, actor, "imported")
	if !ok {
		return
	}
	out := ChatImportedResponse{Agents: []string{}}
	for _, agent := range b.chatAgents(login) {
		done, err := st.Imported(rooms.DM(agent, login))
		if err != nil {
			b.audit("chat", actor, "error", "imported "+agent+": "+err.Error())
			refuse(w, ReasonChatUnavailable, "web chat is unavailable", http.StatusServiceUnavailable)
			return
		}
		if done {
			out.Agents = append(out.Agents, agent)
		}
	}
	writeJSON(w, out)
}

// handleOperatorChatImport writes old hub history into a room, once. Only
// a row's sender side, text and time are read: the sender becomes one of
// the room's two parties, and the store marks every row imported, so no
// row carries a key, an id, a tier or a delivery state from the request.
// Imported rows are never in the sent ledger, so none can verify. A row
// from neither side, without a time, or with text the store refuses is
// skipped; the newest chatImportRows are kept.
func (b *Broker) handleOperatorChatImport(w http.ResponseWriter, r *http.Request) {
	var req ChatImportRequest
	if err := decodeBody(w, r, chatImportBodyLimit, &req); err != nil {
		b.audit("chat", "remote", "deny", "import: bad body")
		refuse(w, ReasonChatBadImport, "bad request", http.StatusBadRequest)
		return
	}
	actor := chatActor(req.Login)
	st, ok := b.chatStoreOr503(w, actor, "import")
	if !ok {
		return
	}
	room, _, slug, ok := b.chatRoom(req.Login, req.Agent, "", rooms.Post)
	if !ok {
		b.chatRefuseRoom(w, actor, "import "+boundedLogin(req.Agent))
		return
	}
	if !b.importAllowed(req.Login) {
		b.audit("chat", actor, "deny", "import "+slug+": a contact with agent messages on")
		refuse(w, ReasonChatNoImport, "no import for a contact while agent messages are on", http.StatusForbidden)
		return
	}
	user, agent := rooms.User(req.Login).String(), rooms.Agent(slug).String()
	rows := make([]msgstore.Message, 0, len(req.Messages))
	for _, m := range req.Messages {
		var from string
		switch {
		case m.From == "user" || strings.HasPrefix(m.From, "user:"):
			from = user
		case m.From == "agent" || strings.HasPrefix(m.From, "agent:"):
			from = agent
		default:
			continue
		}
		if m.Time.IsZero() || msgstore.CheckText(m.Text, msgstore.MaxText) != nil {
			continue
		}
		rows = append(rows, msgstore.Message{From: from, Text: m.Text, Time: m.Time})
	}
	slices.SortStableFunc(rows, func(x, y msgstore.Message) int { return x.Time.Compare(y.Time) })
	if len(rows) > chatImportRows {
		rows = rows[len(rows)-chatImportRows:]
	}
	if err := st.Import(room, rows); err != nil {
		if errors.Is(err, msgstore.ErrImported) {
			b.audit("chat", actor, "deny", "import "+slug+": already imported")
			refuse(w, ReasonChatImported, "the room is already imported", http.StatusConflict)
			return
		}
		b.audit("chat", actor, "error", "import "+slug+": "+err.Error())
		refuse(w, ReasonChatUnavailable, "web chat is unavailable", http.StatusServiceUnavailable)
		return
	}
	b.audit("chat", actor, "allow", "import "+slug, "rows", len(rows), "skipped", len(req.Messages)-len(rows))
	writeJSON(w, struct {
		Imported int `json:"imported"`
	}{len(rows)})
}

// deliveryState is the store's word for a delivery result. A send the hub
// held reached it and is delivered when the agent next runs: ok.
func deliveryState(err error) string {
	if err == nil || errors.Is(err, agentrt.ErrMessageHeld) {
		return msgstore.DeliveryOK
	}
	return msgstore.DeliveryFailed
}
