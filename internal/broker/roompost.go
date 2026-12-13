package broker

// The one path of every party message (plan 1.5): a person's post on the
// page, an agent's chat_send, and msg send between agents. The broker
// decides who may post (rooms.Table.May), picks the recipients
// (rooms.Table.Address), applies the hourly budgets, signs the message,
// stores it on the chat server with every recipient pending, and only then
// delivers it: into the in-memory queue for an agent that runs, into the
// disk queue for one that does not. Nothing is delivered that is not stored,
// and nothing read back from the server is ever delivered: the broker
// delivers only what it posted itself, in the same call.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/mention"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/sentledger"
)

// ChatServer is the chat server as the broker uses it: chatclient.Client.
// Every answer is untrusted: a message passes acceptMessage before it is
// used, and states, marks and counts decide nothing.
type ChatServer interface {
	Post(ctx context.Context, m msgstore.Message) (uint64, error)
	History(ctx context.Context, room string, before, after uint64, limit int) ([]msgstore.Message, bool, error)
	Mark(ctx context.Context, room string, mark chatclient.Mark) error
	Summary(ctx context.Context, reader string, rooms []string) (map[string]chatclient.Summary, error)
}

// roomJoins is when a party joined a room (the room book, package 14). nil:
// every member joined at the start of time.
type roomJoins interface {
	joined(room string, p rooms.Party) (time.Time, bool)
}

// errChatOff: no chat server, no identity, or the server is down. Every
// chat route answers 503 and nothing is posted or delivered.
var errChatOff = errors.New("chat is unavailable")

// chatOn is nil when the broker can post and read now.
func (b *Broker) chatOn() error {
	if b.chat == nil || b.chatID == nil || b.rooms == nil {
		return errChatOff
	}
	if b.chatReady != nil && !b.chatReady() {
		return errChatOff
	}
	return nil
}

// fullParty is p's party string at the chat server: with this instance's
// UUID.
func (b *Broker) fullParty(p rooms.Party) string {
	switch p.Kind {
	case rooms.KindAgent:
		return ids.Party{Kind: ids.KindAgent, Instance: b.chatID.ID(), Name: p.Name}.String()
	case rooms.KindUser:
		return ids.Party{Kind: ids.KindUser, Instance: b.chatID.ID(), Name: p.Name}.String()
	}
	return ""
}

// systemParty is this instance's system party.
func (b *Broker) systemParty() string {
	return ids.Party{Kind: ids.KindSystem, Instance: b.chatID.ID()}.String()
}

// partySystem is the local form of the system party.
const partySystem = "system"

// localParty is a party string of this instance in its local form
// ("agent:<slug>", "user:<login>" or "system"), or false.
func (b *Broker) localParty(s string) (string, bool) {
	p, ok := ids.ParseParty(s)
	if !ok || p.Instance != b.chatID.ID() {
		return "", false
	}
	switch p.Kind {
	case ids.KindAgent:
		return rooms.Agent(p.Name).String(), true
	case ids.KindUser:
		return rooms.User(p.Name).String(), true
	case ids.KindSystem:
		return partySystem, true
	}
	return "", false
}

// parseLocal is a local party string as a rooms party.
func parseLocal(s string) (rooms.Party, bool) {
	kind, name, ok := strings.Cut(s, ":")
	if !ok || name == "" {
		return rooms.Party{}, false
	}
	switch rooms.Kind(kind) {
	case rooms.KindAgent:
		return rooms.Agent(name), true
	case rooms.KindUser:
		return rooms.User(name), true
	}
	return rooms.Party{}, false
}

// roomID is the chat server's id of the local room key.
func (b *Broker) roomID(key string) string { return ids.Room(b.chatID.ID(), key) }

// roomKey turns a room id back into its local key, among keys.
func (b *Broker) roomKey(id string, keys []string) (string, bool) {
	if !ids.ValidRoom(id) {
		return "", false
	}
	for _, k := range keys {
		if b.roomID(k) == id {
			return k, true
		}
	}
	return "", false
}

// roomName is how the envelope and message_verify name a room.
func roomName(key string) string {
	switch {
	case strings.HasPrefix(key, "room:"):
		return strings.TrimPrefix(key, "room:")
	case strings.HasPrefix(key, "page:"):
		return "page room " + strings.TrimPrefix(key, "page:")[:8]
	case strings.HasPrefix(key, "agent:"):
		return "manager room"
	}
	return "direct"
}

// roomKind is a key's kind: dm, agent, room or page.
func roomKind(key string) string {
	kind, _, _ := strings.Cut(key, ":")
	return kind
}

// refusal is why a post or a read was refused: the HTTP status, one word,
// a note, and when time alone lifts it.
type refusal struct {
	status  int
	word    string
	note    string
	next    time.Time
	handles []string // unknown_mention: the room's handles
}

func (r *refusal) Error() string { return r.word + ": " + r.note }

// The refusal words of the post path, beside msgstore's text words.
const (
	ReasonChatUnknownMention = "unknown_mention" // 400: the text starts with a name no member has
)

func refuseChat(status int, word, note string) *refusal {
	return &refusal{status: status, word: word, note: note}
}

var (
	refusedOff     = refuseChat(http.StatusServiceUnavailable, ReasonChatUnavailable, "chat is unavailable")
	refusedNoRoom  = refuseChat(http.StatusForbidden, ReasonChatNotAllowed, "no such room, or not allowed in it")
	refusedBadKey  = refuseChat(http.StatusBadRequest, ReasonChatBadKey, "the key is not 1 to 64 of [A-Za-z0-9-]")
	refusedReused  = refuseChat(http.StatusConflict, ReasonChatKeyReused, "the key was used for another text")
	refusedNoStore = refuseChat(http.StatusServiceUnavailable, ReasonChatUnavailable, "the message cannot be stored")
)

// postOpts are what a caller adds to a post.
type postOpts struct {
	// wholeRoom is a person's confirmation: "send to the whole room"
	// after an unknown first mention.
	wholeRoom bool
	// to is msg send's one recipient, set by the broker, never parsed
	// from the text.
	to *rooms.Party
	// wake asks to wake a recipient that is not running (msg send), where
	// the sender may.
	wake      bool
	interrupt bool
	// limit is the text limit, msgstore.MaxText when 0.
	limit int
}

// postResult is a stored post: the message in its local form, each
// recipient's state, and the names that resolved to no member.
type postResult struct {
	Msg        msgstore.Message
	States     map[string]string // recipient slug -> msgstore.State*
	Unresolved []string
	// Replay: the key named a post already stored; nothing was delivered.
	Replay bool
	// queued is msg send's answer for its one recipient when it was
	// queued.
	queued queueAnswer
}

// roomPost is one stored post on its way to its recipients.
type roomPost struct {
	msg       msgstore.Message // as stored: full forms, Seq set
	key       string           // the room's local key
	sender    rooms.Party
	tier      string // the person's tier; "" for an agent
	marker    string // the envelope's first line, without the ref
	post      sentledger.Post
	mentioned []rooms.Party
	wake      bool
	interrupt bool
}

// lockFor is the mutex of one key in chatLocks.
func (b *Broker) lockFor(key string) *sync.Mutex {
	m, _ := b.chatLocks.LoadOrStore(key, &sync.Mutex{})
	return m.(*sync.Mutex)
}

// postRoom is the one path of every party message. In order: chat is up;
// May(sender, Post, room); the text and, for a person, the key; the
// recipients (Address, or msg send's one); the hourly budgets; the id, the
// signature and the post with every recipient pending (a failure ends here:
// nothing is delivered that is not stored); then each recipient's delivery
// (deliverRoom) and its state. A person's key that names a stored post of
// the same text answers that post again and delivers nothing.
func (b *Broker) postRoom(ctx context.Context, sender rooms.Party, room, text, key string, opt postOpts) (postResult, *refusal) {
	if b.chatOn() != nil {
		return postResult{}, refusedOff
	}
	if !b.rooms.May(sender, rooms.Post, room) {
		return postResult{}, refusedNoRoom
	}
	tier := ""
	if sender.Kind == rooms.KindUser {
		tier = b.rooms.Tier(sender.Name)
		if !msgstore.ValidKey(key) {
			return postResult{}, refusedBadKey
		}
	} else if key != "" {
		return postResult{}, refusedBadKey
	}
	limit := msgstore.MaxText
	if opt.limit > 0 {
		limit = min(opt.limit, msgstore.MaxText)
	}
	if word := msgstore.TextReason(text, limit); word != "" {
		return postResult{}, refuseChat(http.StatusBadRequest, word, "the text is refused: "+word)
	}
	var a rooms.Addressing
	if opt.to != nil {
		if !b.rooms.May(*opt.to, rooms.Post, room) {
			return postResult{}, refusedNoRoom
		}
		a = rooms.Addressing{To: []rooms.Party{*opt.to}}
		if opt.to.Kind == rooms.KindAgent {
			a.Deliver = []rooms.Party{*opt.to}
		}
	} else {
		names, first := mention.Names(text)
		var ok bool
		if a, ok = b.rooms.Address(sender, room, names, first); !ok {
			return postResult{}, refusedNoRoom
		}
		if a.UnknownFirst != "" && !(opt.wholeRoom && sender.Kind == rooms.KindUser) {
			r := refuseChat(http.StatusBadRequest, ReasonChatUnknownMention,
				"no member of this room is called "+boundedLogin(a.UnknownFirst)+"; mention a member, or escape the @")
			r.handles = b.roomHandles(room, sender)
			return postResult{}, r
		}
	}
	contacts := b.rooms.HoldsContact(room)
	// One room's posts are stored and queued in order, and one sender's
	// budgets are checked and taken together.
	rl := b.lockFor("room\x00" + room)
	rl.Lock()
	defer rl.Unlock()
	sl := b.lockFor("sender\x00" + sender.String())
	sl.Lock()
	defer sl.Unlock()
	now := b.now()
	takes, r := b.postBudget(ctx, sender, tier, room, a, contacts, jsonSize(text), now)
	if r != nil {
		return postResult{}, r
	}
	id, err := ids.NewMessage(b.chatID.ID())
	if err != nil {
		b.audit("chat", sender.String(), "error", "post: "+err.Error())
		return postResult{}, refusedNoStore
	}
	m := msgstore.Message{ID: id, Room: b.roomID(room), From: b.fullParty(sender), Kind: msgstore.KindMsg,
		Text: text, Time: now.UTC(), Tier: tier, Key: key, States: map[string]string{}}
	for _, p := range a.To {
		m.To = append(m.To, b.fullParty(p))
	}
	for _, p := range a.Deliver {
		m.States[b.fullParty(p)] = msgstore.StatePending
	}
	m.Sig = b.chatID.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To,
		Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text})
	// The post runs on the broker's own context, not the request's: a
	// caller that drops its request mid-post must not leave a stored
	// message no budget counted.
	pctx, cancel := context.WithTimeout(b.background(), chatCallTimeout)
	seq, err := b.chat.Post(pctx, m)
	cancel()
	if err != nil {
		var ce *chatclient.Error
		if errors.As(err, &ce) && ce.Word == chatserver.WordKeyReused && ce.Message != nil {
			return b.replay(sender, m, *ce.Message)
		}
		// The server may have stored it anyway; a replay of its key then
		// answers it failed (replay), never on its way.
		b.lostPosts.Store(m.ID, struct{}{})
		b.audit("chat", sender.String(), "error", "post in "+roomKind(room)+" room: "+err.Error())
		return postResult{}, refusedNoStore
	}
	m.Seq = seq
	for _, t := range takes {
		t.take(now)
	}
	local := m
	local.From, local.To, local.States = sender.String(), nil, map[string]string{}
	for _, q := range a.To {
		local.To = append(local.To, q.String())
	}
	b.publishChat(ChatEvent{Kind: "message", Room: m.Room, ID: m.ID, FromKind: string(sender.Kind)})
	res := postResult{Msg: local, States: map[string]string{}, Unresolved: a.Unresolved}
	mentioned := a.To
	if a.UnknownFirst != "" {
		mentioned = nil // a confirmed whole-room post: it never wakes
	}
	p := roomPost{msg: m, key: room, sender: sender, tier: tier, mentioned: mentioned, wake: opt.wake, interrupt: opt.interrupt,
		marker: b.roomMarker(room, sender, tier, contacts),
		post:   sentledger.Post{MsgID: m.ID, Room: roomName(room), Contacts: contacts}}
	for _, q := range a.To {
		if h := b.rooms.Handle(q); h != "" {
			p.post.To = append(p.post.To, h)
		}
	}
	b.audit("chat", sender.String(), "allow", "post in "+roomKind(room)+" room", "id", m.ID, "tier", tier,
		"chars", utf8.RuneCountInString(text), "to", len(a.To), "deliver", len(a.Deliver))
	phases := b.phases(ctx, a.Deliver)
	for _, to := range a.Deliver {
		state, qa := b.deliverRoom(p, to, phases[to.Name])
		res.States[to.Name] = state
		if opt.to != nil && *opt.to == to {
			res.queued = qa
		}
	}
	res.Msg.States = map[string]string{}
	for slug, st := range res.States {
		res.Msg.States[rooms.Agent(slug).String()] = st
	}
	return res, nil
}

// replay answers a key the server says another stored message holds. That
// message must pass acceptMessage and be the sender's own: the client checks
// only its room. The same text is a replay and delivers nothing; another
// text is key-reused.
func (b *Broker) replay(sender rooms.Party, sent, held msgstore.Message) (postResult, *refusal) {
	prev, ok := b.acceptMessage(sent.Room, held)
	if !ok || prev.From != sender.String() || prev.Kind != msgstore.KindMsg || prev.Key != sent.Key {
		b.audit("chat", sender.String(), "error", "post: the server answered a reused key with a message that is not the sender's")
		return postResult{}, refusedNoStore
	}
	if prev.Text != sent.Text {
		return postResult{}, refusedReused
	}
	_, lost := b.lostPosts.Load(prev.ID)
	states := map[string]string{}
	for p, st := range prev.States {
		q, ok := parseLocal(p)
		if !ok {
			continue
		}
		if lost && st == msgstore.StatePending {
			// Its first post failed as far as this broker knows, so nothing
			// delivers it: say so.
			st = msgstore.StateFailed
			prev.States[p] = st
			b.setStateLater(sent.Room, prev.ID, q, st)
		}
		states[q.Name] = st
	}
	return postResult{Msg: prev, States: states, Replay: true}, nil
}

// roomHandles lists the handles of a room's members but the sender, for an
// unknown_mention refusal: the sender is in the room, so it reads them
// anyway (chat_rooms lists them).
func (b *Broker) roomHandles(room string, sender rooms.Party) []string {
	members, _ := b.rooms.Members(room)
	var out []string
	for _, m := range members {
		if h := b.rooms.Handle(m); h != "" && m != sender {
			out = append(out, h)
		}
	}
	slices.Sort(out)
	return out
}

// senderWords is how the envelope names a sender: an agent's name, a
// person's handle, or the person's tier when they have none.
func (b *Broker) senderWords(p rooms.Party, tier string) string {
	if p.Kind == rooms.KindAgent {
		return p.Name
	}
	if h := b.rooms.Handle(p); h != "" {
		return h
	}
	return tier
}

// roomMarker is the envelope's first line, without the ref (plan 3.5).
func (b *Broker) roomMarker(room string, sender rooms.Party, tier string, contacts bool) string {
	who := tier
	if sender.Kind == rooms.KindAgent {
		who = "agent"
	}
	from := b.senderWords(sender, tier) + " (" + who + ")"
	switch roomKind(room) {
	case "dm":
		return "[lever: direct from " + from + "]"
	case "agent":
		return "[lever: manager room from " + from + "]"
	}
	name := roomName(room)
	if contacts {
		name += " (contacts)"
	}
	return "[lever: room " + name + " from " + from + "]"
}

// ledgerKind is the sent-ledger kind of a post from sender: who wrote it,
// from the broker's own facts only.
func (b *Broker) ledgerKind(sender rooms.Party, tier string) string {
	switch {
	case sender.Kind == rooms.KindUser:
		return sentledger.WebKind(tier, sender.Name)
	case sender.Name == b.managerSlug:
		return sentledger.KindManager
	}
	return sentledger.WorkerKind(sender.Name)
}

// senderCN is the sender's identity for the queue and notices: an agent's
// certificate CN, or the person's local party string.
func (b *Broker) senderCN(p rooms.Party) string {
	if p.Kind == rooms.KindAgent {
		if cn, _, _, ok := b.identity(p.Name); ok {
			return cn
		}
	}
	return p.String()
}

// phases reads, once, the phase of each agent of to. A failed read leaves
// every phase unknown (""), and such a recipient is treated as running: the
// send then fails or succeeds on its own.
func (b *Broker) phases(ctx context.Context, to []rooms.Party) map[string]string {
	out := map[string]string{}
	if len(to) == 0 || b.runtime == nil {
		return out
	}
	pctx, cancel := context.WithTimeout(ctx, cmp.Or(b.msgPhaseTimeout, msgPhaseTimeoutDefault))
	defer cancel()
	agents, err := b.runtime.List(pctx, b.instanceProject)
	if err != nil {
		b.audit("chat", "lever", "error", "phases: "+err.Error()+" (sending without the check)")
		for _, p := range to {
			out[p.Name] = phaseUnknown
		}
		return out
	}
	for _, p := range to {
		a := agentrt.FindAgent(agents, p.Name)
		switch {
		case a == nil:
			out[p.Name] = ""
		case agentrt.RunningContainerDown(agentrt.PhaseLabel(a.Phase), a.ContainerStatus):
			out[p.Name] = phaseRunningContainerDown
		default:
			out[p.Name] = agentrt.PhaseLabel(a.Phase)
		}
	}
	return out
}

// phaseUnknown is a phase that could not be read.
const phaseUnknown = "unknown"

// deliverRoom hands one stored post to one recipient agent and records its
// state: the in-memory queue for an agent that runs, the disk queue for one
// that does not, skipped for a contact's post to an agent that is not
// running or whose session is not fresh. A full queue fails this recipient
// only.
func (b *Broker) deliverRoom(p roomPost, to rooms.Party, phase string) (string, queueAnswer) {
	cn, slug, _, ok := b.identity(to.Name)
	if !ok {
		return b.endState(p, to, msgstore.StateFailed, "not an agent of this instance"), queueAnswer{}
	}
	running := phase == agentrt.PhaseRunning || phase == phaseUnknown
	if p.tier == rooms.TierContact {
		// Stage 1's rule in every room: a contact's post reaches only a
		// running agent whose session is fresh; it is never queued.
		if !running {
			return b.endState(p, to, msgstore.StateSkipped, "not running"), queueAnswer{}
		}
		if b.contactSession == nil {
			return b.endState(p, to, msgstore.StateSkipped, "no session check is wired"), queueAnswer{}
		}
		if err := b.contactSession(slug); err != nil {
			return b.endState(p, to, msgstore.StateSkipped, "session: "+err.Error()), queueAnswer{}
		}
	}
	kind := b.ledgerKind(p.sender, p.tier)
	if running {
		post := p.post
		compose := func(ref string) string { return markedBody(p.marker, ref, p.msg.Text) }
		e, err := b.beginSend(cn, slug, kind, &post, compose)
		if errors.Is(err, errSentOff) {
			// No ledger (tests only: chat needs the state directory outside
			// the tree): the post goes out unrecorded and cannot verify.
			e, err = sentledger.Sent{Recipient: cn, Slug: slug, Kind: kind, Body: compose("")}, nil
		}
		if err != nil {
			return b.endState(p, to, msgstore.StateFailed, "the delivery cannot be recorded"), queueAnswer{err: errNotRecorded}
		}
		d := webDelivery{p: p, e: e, slug: slug, cn: cn, gen: b.queueGeneration(cn, slug)}
		if p.sender.Kind == rooms.KindAgent {
			d.senderGen = b.senderGeneration(b.senderCN(p.sender))
		}
		if why := b.webQueue.add(d); why != "" {
			return b.endState(p, to, msgstore.StateFailed, why), queueAnswer{}
		}
		return msgstore.StatePending, queueAnswer{}
	}
	// Only a mention wakes, and only for a sender who may wake by today's
	// rule (wakeRefusal): an operator, or the manager. A whole-room post
	// never wakes; msg send asks with wake, and its target is its mention.
	waker := ""
	switch {
	case p.sender.Kind == rooms.KindUser && p.tier == rooms.TierOperator && slices.Contains(p.mentioned, to):
		waker = operatorActor
	case p.sender.Kind == rooms.KindAgent && p.wake && slices.Contains(p.mentioned, to):
		waker = b.senderCN(p.sender)
	}
	ans, err := b.enqueue(b.background(), queuedSend{caller: b.senderCN(p.sender), to: to.String(), recipientCN: cn, slug: slug,
		kind: kind, phase: phase, body: p.msg.Text, interrupt: p.interrupt, waker: waker, wake: waker != "",
		room: &queuedRoom{Room: p.key, MsgID: p.msg.ID, From: p.sender.String(), Tier: p.tier, Marker: p.marker, Post: p.post}})
	if err != nil {
		why := "the queue could not take it"
		if full := (*queueFullError)(nil); errors.As(err, &full) {
			why = full.detail()
		} else if errors.Is(err, errQueueOff) {
			why = "there is no message queue"
		}
		return b.endState(p, to, msgstore.StateFailed, why), queueAnswer{err: err, phase: phase}
	}
	b.setStateLater(p.msg.Room, p.msg.ID, to, msgstore.StateQueued)
	return msgstore.StateQueued, ans
}

// endState records a final state of one recipient at once, and audits why.
func (b *Broker) endState(p roomPost, to rooms.Party, state, why string) string {
	b.audit("chat", p.sender.String(), "deny", "deliver "+p.msg.ID+" to "+to.Name+": "+why, "delivery", state)
	b.setStateLater(p.msg.Room, p.msg.ID, to, state)
	return state
}

// setStateLater is setState in the background, so a slow server holds no
// room's lock; settle waits for it.
func (b *Broker) setStateLater(roomID, msgID string, to rooms.Party, state string) {
	b.webQueue.jobs.Add(1)
	go func() {
		defer b.webQueue.jobs.Done()
		b.setState(roomID, msgID, to, state)
	}()
}

// setState writes one recipient's delivery state back to the chat server.
// The server's states are its own records: nothing in the broker reads them
// to decide anything, so a failure is audited only.
func (b *Broker) setState(roomID, msgID string, to rooms.Party, state string) {
	if b.chatOn() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(b.background(), chatCallTimeout)
	defer cancel()
	err := b.chat.Mark(ctx, roomID, chatclient.Mark{Kind: chatserver.MarkDelivery, ID: msgID, Party: b.fullParty(to), State: state})
	if err != nil {
		b.audit("chat", "lever", "error", "deliver "+msgID+": recording "+state+": "+err.Error())
		return
	}
	b.publishChat(ChatEvent{Kind: "delivery", Room: roomID, ID: msgID})
}

// chatCallTimeout bounds one call to the chat server from background work.
const chatCallTimeout = 30 * time.Second

// postSystem writes one system line into room: a fixed sentence the broker
// built, signed, delivered to no agent.
func (b *Broker) postSystem(ctx context.Context, room, text string) error {
	if err := b.chatOn(); err != nil {
		return err
	}
	if err := msgstore.CheckText(text, msgstore.MaxText); err != nil {
		return err
	}
	id, err := ids.NewMessage(b.chatID.ID())
	if err != nil {
		return err
	}
	m := msgstore.Message{ID: id, Room: b.roomID(room), From: b.systemParty(), Kind: msgstore.KindSystem,
		Text: text, Time: b.now().UTC(), States: map[string]string{}}
	m.Sig = b.chatID.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, Kind: m.Kind, Time: m.Time, Text: m.Text})
	if _, err := b.chat.Post(ctx, m); err != nil {
		return err
	}
	b.publishChat(ChatEvent{Kind: "message", Room: m.Room, ID: m.ID, FromKind: partySystem})
	return nil
}

// errNotAllowed is the one refusal of a read for an unknown room and for a
// room the reader may not read.
var errNotAllowed = errors.New("no such room, or not allowed in it")

// readRoom is a page of room as reader may read it: May(reader, Read,
// room), then the server's page, then acceptMessage on every message and
// the join bound. It never delivers anything, whatever the server returns.
func (b *Broker) readRoom(ctx context.Context, reader rooms.Party, room string, before uint64, limit int) ([]msgstore.Message, bool, error) {
	if err := b.chatOn(); err != nil {
		return nil, false, err
	}
	if !b.rooms.May(reader, rooms.Read, room) {
		return nil, false, errNotAllowed
	}
	id := b.roomID(room)
	msgs, more, err := b.chat.History(ctx, id, before, 0, limit)
	if err != nil {
		return nil, false, err
	}
	joined, bound := time.Time{}, false
	if b.joins != nil {
		joined, bound = b.joins.joined(room, reader)
	}
	out := make([]msgstore.Message, 0, len(msgs))
	for _, m := range msgs {
		am, ok := b.acceptMessage(id, m)
		if !ok || bound && am.Time.Before(joined) {
			continue
		}
		out = append(out, am)
	}
	return out, more, nil
}

// sweepOldPending marks failed every recipient an earlier broker left
// pending in a post before started (plan 1.5). The in-memory queue died with
// that broker, so such a post will never be delivered; queued states stay,
// since the disk queue owns them. It reads only messages that pass
// acceptMessage, and never sends anything. It waits for chat, then tries
// again every sweepRetry the rooms it could not finish, until each is done
// or the broker stops.
func (b *Broker) sweepOldPending(started time.Time) {
	defer b.sweepJob.Done()
	var left []string // nil: every room
	first := true
	for {
		if b.chatOn() == nil {
			if first {
				left, first = b.rooms.AllRooms(), false
			}
			left = b.sweepRooms(left, started)
			if len(left) == 0 {
				return
			}
		}
		t := time.NewTimer(cmpDuration(b.sweepEvery, sweepRetry))
		select {
		case <-b.sweepStop:
			t.Stop()
			return
		case <-b.background().Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

// sweepRetry is how long the pending sweep waits before it looks again.
const sweepRetry = time.Minute

// sweepRooms sweeps each room of keys and returns those it could not
// finish.
func (b *Broker) sweepRooms(keys []string, started time.Time) (failed []string) {
	n := 0
	for _, key := range keys {
		id := b.roomID(key)
		done, err := b.sweepRoom(id, started)
		n += done
		if err != nil {
			failed = append(failed, key)
		}
	}
	if n > 0 {
		b.audit("chat", "broker", "allow", "start: recipients left pending by an earlier broker marked failed", "failed", n)
	}
	if len(failed) > 0 {
		b.audit("chat", "broker", "error", "start: rooms whose pending recipients could not be swept yet", "rooms", len(failed))
	}
	return failed
}

func (b *Broker) sweepRoom(id string, started time.Time) (n int, err error) {
	ctx, cancel := context.WithTimeout(b.background(), chatCallTimeout)
	defer cancel()
	var before uint64
	for {
		msgs, more, err := b.chat.History(ctx, id, before, 0, chatserver.MaxPage)
		if err != nil {
			return n, err
		}
		for _, m := range msgs {
			am, ok := b.acceptMessage(id, m)
			if !ok || !am.Time.Before(started) {
				continue
			}
			for party, st := range am.States {
				q, ok := parseLocal(party)
				if !ok || st != msgstore.StatePending {
					continue
				}
				if err := b.chat.Mark(ctx, id, chatclient.Mark{Kind: chatserver.MarkDelivery, ID: m.ID, Party: b.fullParty(q), State: msgstore.StateFailed}); err != nil {
					return n, err
				}
				n++
			}
		}
		// A server that does not page back (the same or a later number)
		// would loop: stop.
		if !more || len(msgs) == 0 || before != 0 && msgs[0].Seq >= before {
			return n, nil
		}
		before = msgs[0].Seq
	}
}

// ChatEvent is one line of the events stream: a hint that a room changed.
// It carries ids and the sender's local party, never text.
type ChatEvent struct {
	Kind     string `json:"kind"` // message | delivery | read
	Room     string `json:"room"` // the room id
	ID       string `json:"id,omitempty"`
	FromKind string `json:"from_kind,omitempty"` // agent | user | system: who wrote the message or moved the mark
}

// chatHub fans the broker's own chat events out to the events streams. A
// subscriber that falls chatHubBuffer events behind is dropped; its reader
// reconnects and reads again.
type chatHub struct {
	mu   sync.Mutex
	subs map[chan ChatEvent]struct{}
}

const chatHubBuffer = 64

func (h *chatHub) subscribe() (<-chan ChatEvent, func()) {
	ch := make(chan ChatEvent, chatHubBuffer)
	h.mu.Lock()
	if h.subs == nil {
		h.subs = map[chan ChatEvent]struct{}{}
	}
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			if _, ok := h.subs[ch]; ok {
				delete(h.subs, ch)
				close(ch)
			}
		})
	}
}

func (b *Broker) publishChat(e ChatEvent) {
	h := &b.chatEvents
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- e:
		default:
			delete(h.subs, ch)
			close(ch)
		}
	}
}

// chatFailNote is a refusal's text with its word, for an agent's answer.
func chatFailNote(r *refusal) string { return fmt.Sprintf("%s (%s)", r.note, r.word) }
