package broker

// The one path of every party message (plan 1.5): a person's post on the
// page, an agent's chat_send, and msg send between agents. The broker
// decides who may post (b.roomq().May), picks the recipients
// (b.roomq().Address), applies the hourly budgets, signs the message,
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
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/chatclient"
	"github.com/stevegeek/lever/v2/internal/chatserver"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/mention"
	"github.com/stevegeek/lever/v2/internal/msgstore"
	"github.com/stevegeek/lever/v2/internal/rooms"
	"github.com/stevegeek/lever/v2/internal/sentledger"
)

// ChatServer is the chat server as the broker uses it: chatclient.Client.
// Every answer is untrusted: a message passes acceptMessage before it is
// used, and states, marks and counts decide nothing.
type ChatServer interface {
	Post(ctx context.Context, m msgstore.Message) (uint64, error)
	History(ctx context.Context, room string, before, after uint64, limit int) ([]msgstore.Message, bool, error)
	Mark(ctx context.Context, room string, mark chatclient.Mark) error
	Summary(ctx context.Context, reader string, rooms []string) (map[string]chatclient.Summary, error)
	PutFile(ctx context.Context, room, sha string, size int64, r io.Reader) error
	GetFile(ctx context.Context, room, sha, message string) (io.ReadCloser, int64, error)
}

// roomJoins is when a party joined a room (recordJoins). nil: every
// member joined at the start of time.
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

// roomID is the chat server's id of the local room key: a standing key's
// id is the new slot's (ids.DirectSlot, AgentsSlot, NamedSlot), a page or
// retired key names its id (roomspage.go), and a room of another owner's
// key holds its id.
func (b *Broker) roomID(key string) string {
	if b.recRooms != nil {
		if id, ok := b.recRooms.keyID(key); ok {
			return id
		}
		if id, ok := strings.CutPrefix(key, keyJoined); ok && ids.ValidRoom(id) {
			return id
		}
	}
	return ids.Room(b.chatID.ID(), key)
}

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

// roomName is how the envelope, message_verify and the room list name a
// room: a room made on the page by its record's name, a room of another
// owner by the name derived from its id (never the owner's words).
func (b *Broker) roomName(key string) string {
	if b.recRooms != nil {
		if name, ok := b.recRooms.roomName(key); ok {
			return name
		}
	}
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

// keyKind is a key's kind: dm, agent, room, page, or rec (a retired room).
func keyKind(key string) string {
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
	handles []string // unknown_mention: the names a text here may mention
	name    string   // unknown_mention: the refused name, when it is not the text's first
	token   string   // ReasonRoomConfirm: the token that confirms this change
}

func (r *refusal) Error() string { return r.word + ": " + r.note }

// The refusal words of the post path, beside msgstore's text words.
const (
	ReasonChatUnknownMention = "unknown_mention" // 400: the text starts with a name no member has
)

func refuseChat(status int, word, note string) *refusal {
	return &refusal{status: status, word: word, note: note}
}

// tooManyAddressees refuses a post that adding n addressees would take
// past msgstore.MaxParties: it is refused whole, never cut, so nobody is
// left out unseen. Naming the agents with @ addresses fewer.
func tooManyAddressees(m msgstore.Message, n int) *refusal {
	if len(m.To)+n <= msgstore.MaxParties && len(m.States)+n <= msgstore.MaxParties {
		return nil
	}
	return refuseChat(http.StatusConflict, refuseLimit, fmt.Sprintf(
		"this post would have %d addressees, more than the %d one message may have; name the agents it is for with @",
		max(len(m.To), len(m.States))+n, msgstore.MaxParties))
}

var (
	refusedOff     = refuseChat(http.StatusServiceUnavailable, ReasonChatUnavailable, "chat is unavailable")
	refusedNoRoom  = refuseChat(http.StatusForbidden, ReasonChatNotAllowed, "no such room, or not allowed in it")
	refusedBadKey  = refuseChat(http.StatusBadRequest, ReasonChatBadKey, "the key is not 1 to 64 of [A-Za-z0-9-]")
	refusedReused  = refuseChat(http.StatusConflict, ReasonChatKeyReused, "the key was used for another text")
	refusedNoStore = refuseChat(http.StatusServiceUnavailable, ReasonChatUnavailable, "the message cannot be stored")
	refusedNoFile  = refuseChat(http.StatusConflict, refuseNoFile, "a file of the message is not there any more; add it again")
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
	// reply is the sender of the message this one answers (replyTo): an
	// addressee, whether or not the text names it.
	reply *ids.Party
	// files are the message's files; the caller closes them.
	files []postFile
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
	notice    *postNotice // an agent sender's one failure notice; nil for a person
	// missed is missedLine for each recipient that runs, by agent name.
	missed map[string]string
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
//
// The files of a post are stored just before the post, outside every lock.
// When the server has dropped them again by then (the room was cleared in
// between), all of it runs once more.
func (b *Broker) postRoom(ctx context.Context, sender rooms.Party, room, text, key string, opt postOpts) (postResult, *refusal) {
	if len(opt.files) > 0 {
		opt.files = onePerFile(opt.files)
		if strings.TrimSpace(text) == "" {
			text = "" // files need no text
		}
		if sender.Kind == rooms.KindAgent && b.llmEgressClosed(b.senderCN(sender)) {
			// What a closed agent sends, its own or passed on, opens nowhere
			// in place: a page could carry its data out.
			for i := range opt.files {
				opt.files[i].NoPreview = true
			}
		}
	}
	n := newBytes(opt.files)
	if n > 0 && !b.keepsFiles(sender, n) {
		return postResult{}, refuseChat(http.StatusTooManyRequests, refuseFileQuota, fileQuotaNote)
	}
	res, r := b.postOnce(ctx, sender, room, text, key, opt)
	if r == refusedNoFile {
		res, r = b.postOnce(ctx, sender, room, text, key, opt)
	}
	if n > 0 && r == nil && !res.Replay {
		b.fileKept.take(sender.String(), b.now(), n, 0, 0)
	}
	return res, r
}

func (b *Broker) postOnce(ctx context.Context, sender rooms.Party, room, text, key string, opt postOpts) (postResult, *refusal) {
	if b.chatOn() != nil {
		return postResult{}, refusedOff
	}
	if !b.roomq().May(sender, rooms.Post, room) {
		return postResult{}, refusedNoRoom
	}
	tier := ""
	if sender.Kind == rooms.KindUser {
		tier = b.roomq().Tier(sender.Name)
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
	if word := msgstore.TextReason(text, limit); word != "" && (text != "" || len(opt.files) == 0) {
		return postResult{}, refuseChat(http.StatusBadRequest, word, "the text is refused: "+word)
	}
	var a rooms.Addressing
	var foreign []string // the other instances' agents and people it is addressed to, as full parties
	if opt.to != nil {
		if !b.roomq().May(*opt.to, rooms.Post, room) {
			return postResult{}, refusedNoRoom
		}
		a = rooms.Addressing{To: []rooms.Party{*opt.to}}
		if opt.to.Kind == rooms.KindAgent {
			a.Deliver = []rooms.Party{*opt.to}
		}
	} else {
		names, first := mention.Names(text)
		// In a room with other instances a text may also name their agents
		// (foreignMentions). A person who confirmed the whole room gets it
		// whatever the refused name was.
		var r *refusal
		var confirmed string
		if foreign, names, first, r = b.foreignMentions(room, sender, text, names, first); r != nil {
			if r.word != ReasonChatUnknownMention || !opt.wholeRoom || sender.Kind != rooms.KindUser {
				return postResult{}, r
			}
			// Nobody is named then: a member the text also names gets it as
			// one of the room.
			confirmed, names, first = r.name, nil, ""
		}
		var ok bool
		if a, ok = b.roomq().Address(sender, room, names, first); !ok {
			return postResult{}, refusedNoRoom
		}
		if confirmed != "" {
			a.Unresolved = []string{confirmed}
		}
		if a.UnknownFirst != "" && !(opt.wholeRoom && sender.Kind == rooms.KindUser) {
			note := "no member of this room is called " + boundedLogin(a.UnknownFirst) + "; mention a member, or escape the @"
			if _, shared := b.multiRoom(room); shared {
				note += "; an agent of another instance is named @agent, or @agent@instance when another member here has that name"
			}
			r := refuseChat(http.StatusBadRequest, ReasonChatUnknownMention, note)
			r.handles = b.mentionHandles(room, sender)
			return postResult{}, r
		}
		if opt.reply != nil {
			if full := opt.reply.String(); opt.reply.Instance != b.chatID.ID() {
				if !slices.Contains(foreign, full) {
					foreign = append(foreign, full)
				}
			} else if p, ok := b.ownParty(*opt.reply); ok && !slices.Contains(a.To, p) {
				if len(a.To) == 0 {
					a.Deliver = nil
				}
				a.To = append(a.To, p)
				if p.Kind == rooms.KindAgent {
					a.Deliver = append(a.Deliver, p)
				}
			}
		}
		if len(foreign) > 0 && len(a.To) == 0 && a.UnknownFirst == "" {
			a.Deliver = nil // naming only parties of other instances is no whole-room post
		}
	}
	// A post to the whole room: nobody named, or a person confirmed it.
	whole := a.UnknownFirst != "" || len(a.To)+len(foreign) == 0
	contacts := b.roomq().HoldsContact(room)
	if opt.to != nil && contacts {
		// msg send never posts into a room that holds a contact: Between
		// chose a room without one, and a contact may have been added since.
		return postResult{}, refuseChat(http.StatusForbidden, ReasonChatNotAllowed, errContactOnlyRoom.Error())
	}
	size := jsonSize(text)
	// An agent sender's failure notice is released once every delivery is
	// queued, and after the locks below: deferred first, it runs last.
	var notice *postNotice
	defer func() { b.noticeDone(notice, "", "") }()
	// The reads come before the room and sender locks, so a slow chat
	// server or runtime holds up no room and no other post of the sender:
	// the budgets first (cheap, and a sender past them causes no read),
	// then the contact rules from the room's newest page, then the
	// recipients' phases and what each was not sent. The budgets are checked again and taken under
	// the locks. The contact rules hold the agent's own lock for the room
	// from their read until the post is stored, so two posts of one agent
	// cannot both pass them on the same page.
	if _, r := b.postBudget(sender, tier, room, a, contacts, size, b.now()); r != nil {
		return postResult{}, r
	}
	if r := b.putFiles(sender, room, opt.files); r != nil {
		return postResult{}, r
	}
	if sender.Kind == rooms.KindAgent && contacts {
		cl := b.lockFor("contact\x00" + sender.Name + "\x00" + room)
		cl.Lock()
		defer cl.Unlock()
		if r := b.contactRule(ctx, sender.Name, room); r != nil {
			return postResult{}, r
		}
	}
	phases := b.phases(a.Deliver)
	missed := b.missedLines(room, a.Deliver, phases)
	// One room's posts are stored and queued in order, and one sender's
	// budgets are checked and taken together. Lock order: contact, room,
	// sender.
	rl := b.lockFor("room\x00" + room)
	rl.Lock()
	defer rl.Unlock()
	sl := b.lockFor("sender\x00" + sender.String())
	sl.Lock()
	defer sl.Unlock()
	if b.roomq().HoldsContact(room) != contacts {
		// A contact was added or removed during the reads: the rules
		// checked, or skipped, no longer apply. The sender sends again.
		if opt.to != nil {
			return postResult{}, refuseChat(http.StatusForbidden, ReasonChatNotAllowed, errContactOnlyRoom.Error())
		}
		return postResult{}, refuseChat(http.StatusServiceUnavailable, ReasonChatUnavailable, "the room changed during the post; send again")
	}
	if r := b.ensureRoom(sender, room); r != nil {
		return postResult{}, r
	}
	now := b.now()
	takes, r := b.postBudget(sender, tier, room, a, contacts, size, now)
	if r != nil {
		return postResult{}, r
	}
	id, err := ids.NewMessage(b.chatID.ID())
	if key != "" {
		id, err = ids.NewKeyedMessage(b.chatID.ID(), b.fullParty(sender), b.roomID(room), key)
	}
	if err != nil {
		b.audit("chat", sender.String(), "error", "post: "+err.Error())
		return postResult{}, refusedNoStore
	}
	m := msgstore.Message{ID: id, Room: b.roomID(room), From: b.fullParty(sender), Kind: msgstore.KindMsg,
		Text: text, Time: now.UTC(), Tier: tier, Key: key, Files: signedFiles(opt.files), States: map[string]string{}}
	if _, shared := b.multiRoom(room); shared {
		// A shared room takes no tier: the server refuses one, and what a
		// person is to another instance is that instance's word, never this
		// one's (T2080).
		m.Tier = ""
	}
	sid, shared := b.multiRoom(room)
	address := func() *refusal {
		m.To, m.States = nil, map[string]string{}
		for _, p := range a.To {
			m.To = append(m.To, b.fullParty(p))
		}
		for _, p := range a.Deliver {
			m.States[b.fullParty(p)] = msgstore.StatePending
		}
		recipients := foreign
		if shared && whole {
			// A whole-room post in a shared room goes to the other instances'
			// agents the room names, each starting pending: their own brokers
			// move it. Naming a local agent keeps the post local.
			var known bool
			if recipients, known = b.recRooms.recordRecipients(sid); !known {
				return refuseChat(http.StatusServiceUnavailable, ReasonChatUnavailable, recordNotHere)
			}
		}
		if len(recipients) > 0 {
			if r := tooManyAddressees(m, len(recipients)); r != nil {
				return r
			}
		}
		for _, s := range recipients {
			m.To = append(m.To, s)
			if p, ok := ids.ParseParty(s); ok && p.Kind == ids.KindAgent {
				m.States[s] = msgstore.StatePending // a person has no delivery
			}
		}
		m.Sig = b.chatID.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To,
			Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text, Files: m.Files})
		return nil
	}
	if r := address(); r != nil {
		return postResult{}, r
	}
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
		if ce != nil && ce.Word == chatserver.WordNoFile {
			return postResult{}, refusedNoFile // not stored
		}
		// The server may have stored it anyway; a replay of its key then
		// answers it failed (replay), never on its way.
		b.lostPosts.add(m.ID, now)
		b.audit("chat", sender.String(), "error", "post in "+keyKind(room)+" room: "+err.Error())
		return postResult{}, refusedNoStore
	}
	m.Seq = seq
	for _, t := range takes {
		t.take(now)
	}
	if sender.Kind == rooms.KindAgent && contacts {
		b.ownPosts.add(room, sender.Name, m.ID, m.Time)
	}
	b.flushStatesLater() // chat answers again: write what it missed
	local := m
	local.From, local.To, local.States = sender.String(), nil, map[string]string{}
	for _, q := range a.To {
		local.To = append(local.To, q.String())
	}
	for _, s := range m.To[len(a.To):] {
		if p, ok := ids.ParseParty(s); !ok {
			continue
		} else if p.Kind == ids.KindAgent {
			local.To = append(local.To, sentledger.RemoteKind(p.Instance, p.Name))
		} else if k := sentledger.RemotePersonKind(p.Instance, p.Name, false); k != "" {
			local.To = append(local.To, k)
		}
	}
	b.publishChat(ChatEvent{Kind: "message", Room: m.Room, ID: m.ID, FromKind: string(sender.Kind)})
	res := postResult{Msg: local, States: map[string]string{}, Unresolved: a.Unresolved}
	mentioned := a.To
	if a.UnknownFirst != "" {
		mentioned = nil // a confirmed whole-room post: it never wakes
	}
	p := roomPost{msg: m, key: room, sender: sender, tier: tier, mentioned: mentioned, wake: opt.wake, interrupt: opt.interrupt,
		marker: b.roomMarker(room, sender, tier, contacts), missed: missed,
		post: sentledger.Post{MsgID: m.ID, Room: b.roomName(room), RoomID: m.Room, Contacts: contacts}}
	for _, q := range a.To {
		if h := b.roomq().Handle(q); h != "" {
			p.post.To = append(p.post.To, h)
		}
	}
	if sender.Kind == rooms.KindAgent {
		scn := b.senderCN(sender)
		p.notice = &postNotice{left: 1, sender: scn, gen: b.senderGeneration(scn), msgID: m.ID}
		notice = p.notice // postRoom's hold, released once every delivery is queued
	}
	b.audit("chat", sender.String(), "allow", "post in "+keyKind(room)+" room", "id", m.ID, "tier", tier,
		"chars", utf8.RuneCountInString(text), "files", len(m.Files), "to", len(a.To), "deliver", len(a.Deliver))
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
	for s, st := range m.States {
		if p, ok := ids.ParseParty(s); ok && p.Instance != b.chatID.ID() {
			res.Msg.States[sentledger.RemoteKind(p.Instance, p.Name)] = st // pending: its broker moves it
		}
	}
	return res, nil
}

// ensureRoom has the record of an own room in place on the chat server
// before a post or a file of sender goes there. The caller holds the room's
// lock.
func (b *Broker) ensureRoom(sender rooms.Party, room string) *refusal {
	if b.recRooms != nil && isOwnKey(room) {
		// A standing room's record holds its sender before its first row
		// (lazy): written, brought in line and put on the
		// server here, or the post is refused; a room made on the page has
		// its record put here when the server lacks it. Before the post's
		// time is taken, so the row is never before the record's cut.
		if err := b.recRooms.ensure(b.background(), room, sender); err != nil {
			var bound *remoteBoundError
			if errors.As(err, &bound) {
				return refuseChat(http.StatusServiceUnavailable, ReasonChatUnavailable, "this room cannot be made now: the bound of "+bound.Bound+" is reached")
			}
			b.audit("chat", sender.String(), "error", "post in "+keyKind(room)+" room: the room's record: "+err.Error())
			if errors.Is(err, errRecordBudget) {
				return refuseChat(http.StatusServiceUnavailable, ReasonChatUnavailable, "the room's record waits for the chat server's record writes of this hour; send again later")
			}
			return refuseChat(http.StatusServiceUnavailable, ReasonChatUnavailable, "the room's record cannot be written now; send again in a moment")
		}
	}
	return nil
}

// replay answers a key the server says another stored message holds. That
// message must pass acceptMessage, be the sender's own and have been posted
// under that key (its id says so): the client checks only its room. The same
// text is a replay and delivers nothing; another text is key-reused.
func (b *Broker) replay(sender rooms.Party, sent, held msgstore.Message) (postResult, *refusal) {
	if sent.Key == "" {
		// Only a person's post has a key: a key-reused answer to an agent's
		// post is a server that lies.
		b.audit("chat", sender.String(), "error", "post: the server answered key-reused to a post with no key")
		return postResult{}, refusedNoStore
	}
	prev, ok := b.acceptMessage(sent.Room, held)
	if !ok || prev.From != sender.String() || prev.Kind != msgstore.KindMsg || prev.Key != sent.Key {
		b.audit("chat", sender.String(), "error", "post: the server answered a reused key with a message that is not the sender's")
		return postResult{}, refusedNoStore
	}
	if prev.Text != sent.Text || !slices.Equal(prev.Files, sent.Files) {
		return postResult{}, refusedReused
	}
	if !ids.PostedUnder(prev.ID, sent.From, sent.Room, sent.Key) {
		// The key is not signed, the id is: a server that puts this key on
		// an older message with the same text would have the new one taken
		// for stored. The page then sends under a new key.
		b.audit("chat", sender.String(), "error", "post: the server answered a reused key with a message that was not posted under it", "id", prev.ID)
		return postResult{}, refusedReused
	}
	lost := b.lostPosts.has(prev.ID)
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
			b.setStateLater(sent.Room, prev.ID, sender, q, st)
		}
		states[q.Name] = st
	}
	return postResult{Msg: prev, States: states, Replay: true}, nil
}

// roomHandles lists the handles of a room's members of this instance but
// the sender.
func (b *Broker) roomHandles(room string, sender rooms.Party) []string {
	members, _ := b.roomq().Members(room)
	var out []string
	for _, m := range members {
		if h := b.roomq().Handle(m); h != "" && m != sender {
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
	if h := b.roomq().Handle(p); h != "" {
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
	switch keyKind(room) {
	case "dm":
		if sender.Kind == rooms.KindUser {
			// A person's message in the web chat says so: the agent must not
			// read "direct" as a message lever itself sent.
			return "[lever: web chat from " + from + "]"
		}
		return "[lever: direct from " + from + "]"
	case "agent":
		return "[lever: manager room from " + from + "]"
	}
	name := b.roomName(room)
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
	case sender.Name == b.managerSlug && sender.Name != "":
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

// phases reads, once, the phase of each agent of to. It runs on the
// broker's own context with the phase timeout, never the request's: a
// caller that drops its request must not change where a stored post goes.
// A failed read leaves every phase phaseUnknown: deliverRoom then treats
// the recipient as running (the send fails or succeeds on its own), except
// for a contact's post, which is skipped.
func (b *Broker) phases(to []rooms.Party) map[string]string {
	out := map[string]string{}
	if len(to) == 0 || b.runtime == nil {
		return out
	}
	pctx, cancel := context.WithTimeout(b.background(), cmp.Or(b.msgPhaseTimeout, msgPhaseTimeoutDefault))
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
			out[p.Name] = b.messagePhase(p.Name, agentrt.PhaseLabel(a.Phase))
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
	if phase == phaseQuestion && !b.questionHolds(slug, p.tier) {
		phase = agentrt.PhaseRunning
	}
	running := phase == agentrt.PhaseRunning || phase == phaseUnknown
	if p.tier == rooms.TierContact {
		// Stage 1's rule in every room: a contact's post reaches only a
		// running agent whose session is fresh; it is never queued. A phase
		// that could not be read is not running.
		switch phase {
		case agentrt.PhaseRunning:
		case phaseUnknown:
			return b.endState(p, to, msgstore.StateSkipped, "its phase could not be read"), queueAnswer{}
		default:
			return b.endState(p, to, msgstore.StateSkipped, "not running"), queueAnswer{}
		}
		if b.contactSession == nil {
			return b.endState(p, to, msgstore.StateSkipped, "no session check is wired"), queueAnswer{}
		}
		if err := b.contactSession(slug); err != nil {
			return b.endState(p, to, msgstore.StateSkipped, "session: "+err.Error()), queueAnswer{}
		}
	}
	if running {
		d := webDelivery{p: p, slug: slug, cn: cn, gen: b.queueGeneration(cn, slug), notice: p.notice}
		if len(p.msg.Files) > 0 {
			d.wait = &fileWait{} // recorded once the files are here (drainWeb)
		} else if err := b.recordWeb(&d, nil); err != nil {
			// errSentOff included: a post that cannot be recorded is not
			// sent (fail closed), since it could never verify.
			return b.endState(p, to, msgstore.StateFailed, notRecordedWhy), queueAnswer{err: errNotRecorded}
		}
		if p.notice != nil {
			d.senderGen = p.notice.gen
			p.notice.hold()
		}
		if why := b.webQueue.add(d); why != "" {
			b.noticeDone(p.notice, slug, "") // in the answer, not the notice
			return b.endState(p, to, msgstore.StateFailed, why), queueAnswer{}
		}
		return msgstore.StatePending, queueAnswer{}
	}
	return b.queueRoom(p, to, cn, slug, phase)
}

// queueRoom puts one post for one recipient agent on the disk queue. A
// contact's post is never queued: the caller sees to that.
func (b *Broker) queueRoom(p roomPost, to rooms.Party, cn, slug, phase string) (string, queueAnswer) {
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
		kind: b.ledgerKind(p.sender, p.tier), phase: phase, body: p.msg.Text, interrupt: p.interrupt, waker: waker, wake: waker != "",
		room: &queuedRoom{Room: p.key, MsgID: p.msg.ID, Seq: p.msg.Seq, From: p.sender.String(), Tier: p.tier, Marker: p.marker, Post: p.post, Time: p.msg.Time, Files: p.msg.Files}})
	if err != nil {
		why := "the queue could not take it"
		if full := (*queueFullError)(nil); errors.As(err, &full) {
			why = full.detail()
		} else if errors.Is(err, errQueueOff) {
			why = "there is no message queue"
		}
		return b.endState(p, to, msgstore.StateFailed, why), queueAnswer{err: err, phase: phase}
	}
	b.setStateLater(p.msg.Room, p.msg.ID, p.sender, to, msgstore.StateQueued)
	return msgstore.StateQueued, ans
}

// endState records a final state of one recipient at once, and audits why.
func (b *Broker) endState(p roomPost, to rooms.Party, state, why string) string {
	b.audit("chat", p.sender.String(), "deny", "deliver "+p.msg.ID+" to "+to.Name+": "+why, "delivery", state)
	b.setStateLater(p.msg.Room, p.msg.ID, p.sender, to, state)
	return state
}

// setStateLater is setState in the background, so a slow server holds no
// room's lock; settle waits for it.
func (b *Broker) setStateLater(roomID, msgID string, from, to rooms.Party, state string) {
	b.webQueue.jobs.Add(1)
	go func() {
		defer b.webQueue.jobs.Done()
		b.setState(roomID, msgID, from, to, state)
	}()
}

// setState writes one recipient's delivery state back to the chat server.
// The server's states are its own records: nothing in the broker reads them
// to decide anything. A state that cannot be written now (chat is down, or
// the call fails) is kept in a bounded retry list and written once a later
// call succeeds (flushStates). from is the message's sender: its
// delivery event names a person sender only.
func (b *Broker) setState(roomID, msgID string, from, to rooms.Party, state string) {
	w := stateWrite{room: roomID, id: msgID, from: from, to: to, state: state}
	s := b.states.stripe(w.key())
	s.Lock()
	defer s.Unlock()
	if b.chatOn() != nil {
		b.states.put(b, w)
		return
	}
	if err := b.markState(w); err != nil {
		b.audit("chat", "lever", "error", "deliver "+msgID+": recording "+state+": "+err.Error()+" (kept to retry)")
		b.states.put(b, w)
		return
	}
	b.states.drop(w)
	b.flushStatesLater()
}

func (b *Broker) markState(w stateWrite) error {
	if b.recRooms != nil && b.recRooms.closedFor(w.room, w.to) {
		// The agent's span closed (it left the room) or the room is gone:
		// the server takes no state for it, so it is not kept to retry.
		b.audit("chat", "lever", "allow", "deliver "+w.id+": recording "+w.state+": dropped, the recipient is no longer in the room")
		return nil
	}
	ctx, cancel := context.WithTimeout(b.background(), chatCallTimeout)
	defer cancel()
	err := b.chat.Mark(ctx, w.room, chatclient.Mark{Kind: chatserver.MarkDelivery, ID: w.id, Party: b.fullParty(w.to), State: w.state})
	var ce *chatclient.Error
	if errors.As(err, &ce) && ce.Status == http.StatusBadRequest {
		// The room no longer holds the message (its history was cleared, or
		// it was rotated out). No retry changes that, and a kept state holds
		// up every state behind it.
		b.audit("chat", "lever", "allow", "deliver "+w.id+": recording "+w.state+": dropped, the chat server refused it: "+boundedLogin(ce.Word))
		return nil
	}
	if err == nil {
		ev := ChatEvent{Kind: "delivery", Room: w.room, ID: w.id}
		if w.from.Kind == rooms.KindUser {
			ev.Login = w.from.Name
		}
		b.publishChat(ev)
	}
	return err
}

// stateWrite is one recipient's delivery state to write.
type stateWrite struct {
	room, id string
	from, to rooms.Party
	state    string
}

func (w stateWrite) key() string { return w.id + "\x00" + w.to.String() }

// stateRetry is the delivery states that could not be written, newest per
// message and recipient, oldest first, at most stateRetryMax. A stripe lock
// keeps one recipient's writes of one message in order, so a retried
// state never overwrites a newer one.
type stateRetry struct {
	mu       sync.Mutex
	kept     map[string]stateWrite
	order    []string // keys, oldest first; may hold keys no longer kept
	flushing bool
	stripes  [32]sync.Mutex
}

// stateRetryMax bounds the kept states; past it the oldest is dropped.
const stateRetryMax = 1024

func (r *stateRetry) stripe(key string) *sync.Mutex {
	var h uint32 = 2166136261
	for i := 0; i < len(key); i++ {
		h = (h ^ uint32(key[i])) * 16777619
	}
	return &r.stripes[h%uint32(len(r.stripes))]
}

// put keeps w, in place of any older state of its message and recipient.
func (r *stateRetry) put(b *Broker, w stateWrite) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.kept == nil {
		r.kept = map[string]stateWrite{}
	}
	k := w.key()
	if _, ok := r.kept[k]; !ok {
		r.order = append(r.order, k)
	}
	r.kept[k] = w
	for len(r.kept) > stateRetryMax && len(r.order) > 0 {
		old := r.order[0]
		r.order = r.order[1:]
		if x, ok := r.kept[old]; ok {
			delete(r.kept, old)
			b.audit("chat", "lever", "error", "deliver "+x.id+": recording "+x.state+": dropped, too many states wait to be written")
		}
	}
	if len(r.order) > 2*stateRetryMax {
		// Keys drop forgot are stale in order: keep each kept key once.
		seen := map[string]bool{}
		out := r.order[:0]
		for _, k := range r.order {
			if _, ok := r.kept[k]; ok && !seen[k] {
				seen[k] = true
				out = append(out, k)
			}
		}
		r.order = out
	}
}

// drop forgets any kept state of w's message and recipient: a newer one was
// written.
func (r *stateRetry) drop(w stateWrite) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.kept, w.key())
}

// next is the oldest kept state, or false.
func (r *stateRetry) next() (stateWrite, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for len(r.order) > 0 {
		k := r.order[0]
		r.order = r.order[1:]
		if w, ok := r.kept[k]; ok {
			return w, true
		}
	}
	return stateWrite{}, false
}

// len is how many states are kept.
func (r *stateRetry) len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.kept)
}

// flushStatesLater writes the kept states in the background, one flusher
// at a time; settle waits for it.
func (b *Broker) flushStatesLater() {
	r := &b.states
	r.mu.Lock()
	if r.flushing || len(r.kept) == 0 {
		r.mu.Unlock()
		return
	}
	r.flushing = true
	r.mu.Unlock()
	b.webQueue.jobs.Add(1)
	go func() {
		defer b.webQueue.jobs.Done()
		b.flushStates()
		r.mu.Lock()
		r.flushing = false
		r.mu.Unlock()
	}()
}

// flushStates writes the kept states, oldest first, and stops at the first
// failure (chat is still down): that state stays kept.
func (b *Broker) flushStates() {
	r := &b.states
	for b.chatOn() == nil {
		w, ok := r.next()
		if !ok {
			return
		}
		s := r.stripe(w.key())
		s.Lock()
		r.mu.Lock()
		cur, ok := r.kept[w.key()]
		r.mu.Unlock()
		if !ok {
			s.Unlock() // written meanwhile
			continue
		}
		// Under the stripe no other write of this state runs: cur is the
		// newest kept, perhaps newer than w.
		w = cur
		if err := b.markState(w); err != nil {
			r.mu.Lock()
			r.order = append([]string{w.key()}, r.order...)
			r.mu.Unlock()
			s.Unlock()
			return
		}
		r.mu.Lock()
		delete(r.kept, w.key())
		r.mu.Unlock()
		s.Unlock()
	}
}

// chatCallTimeout bounds one call to the chat server from background work.
const chatCallTimeout = 30 * time.Second

// postSystem writes one system line into room: a fixed sentence the broker
// built, signed, delivered to no agent.
func (b *Broker) postSystem(ctx context.Context, room, text string) error {
	if err := b.chatOn(); err != nil {
		return err
	}
	if _, shared := b.multiRoom(room); shared {
		return nil // a shared room takes messages only: the server refuses a system line
	}
	if b.recRooms != nil && isOwnKey(room) {
		if !b.recRooms.systemOK(room) {
			// A system line goes only where a record exists and allows it;
			// it never makes one.
			return nil
		}
		if isPageKey(room) {
			// The record of a room made on the page is on the server before
			// its line (a change whose put failed is put here).
			if err := b.recRooms.ensurePage(ctx, room); err != nil {
				return err
			}
		}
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
// room), then the server's page, then acceptMessage on every message, the
// join bound, and each id once. It never delivers anything, whatever the
// server returns.
func (b *Broker) readRoom(ctx context.Context, reader rooms.Party, room string, before uint64, limit int) ([]msgstore.Message, bool, error) {
	pg, err := b.readRoomPage(ctx, reader, room, before, limit)
	return pg.msgs, pg.more, err
}

// readRoomShown is readRoom for the chat page: in a room with other
// instances it also returns their rows a person may see (of class past or
// unverified too), whose sender is "remote:<instance>/<agent>". An
// agent's read never takes this: what it is told is what the feed
// delivered, and with join.read_all the other current rows.
func (b *Broker) readRoomShown(ctx context.Context, reader rooms.Party, room string, before uint64, limit int) ([]msgstore.Message, bool, error) {
	pg, err := b.readRoomPageWith(ctx, reader, room, before, limit, true)
	return pg.msgs, pg.more, err
}

// roomPage is one page of readRoomPage: the messages that passed, whether
// the server has older ones, the lowest sequence number of the server's
// page, passed or not (0 for an empty page: where the next older page
// starts), and whether the join bound cut a message (everything older is
// before the join too).
type roomPage struct {
	msgs   []msgstore.Message
	more   bool
	oldest uint64
	cut    bool
}

// readRoomPage is readRoom with the facts of roomPage.
func (b *Broker) readRoomPage(ctx context.Context, reader rooms.Party, room string, before uint64, limit int) (roomPage, error) {
	return b.readRoomPageWith(ctx, reader, room, before, limit, false)
}

// readRoomPageWith is readRoomPage that, with foreign, also returns the
// rows of other instances that only a person may see.
func (b *Broker) readRoomPageWith(ctx context.Context, reader rooms.Party, room string, before uint64, limit int, foreign bool) (roomPage, error) {
	if err := b.chatOn(); err != nil {
		return roomPage{}, err
	}
	if !b.roomq().May(reader, rooms.Read, room) {
		return roomPage{}, errNotAllowed
	}
	id := b.roomID(room)
	if b.recRooms != nil && b.recRooms.noRecord(id) {
		// A standing room with no record has no row (4.3): it is answered
		// here, and the server is not asked about an id it does not hold.
		return roomPage{}, nil
	}
	msgs, more, err := b.chat.History(ctx, id, before, 0, limit)
	if err != nil {
		return roomPage{}, err
	}
	var oldest uint64
	for _, m := range msgs {
		if m.Seq != 0 && (oldest == 0 || m.Seq < oldest) {
			oldest = m.Seq
		}
	}
	for _, m := range msgs {
		if mi, _ := ids.MessageInstance(m.ID); mi == b.chatID.ID() && b.recRooms.clearedSince(id, m.Time) {
			more = false // cleared, and the server has yet to delete it: nothing older is shown either
		}
	}
	joined, bound := time.Time{}, false
	if b.joins != nil {
		joined, bound = b.joins.joined(room, reader)
	}
	// A server may repeat a message: each id is shown once, the first time
	// it passes.
	out := make([]msgstore.Message, 0, len(msgs))
	seen := make(map[string]bool, len(msgs))
	cut := false
	for _, m := range msgs {
		if seen[m.ID] {
			continue
		}
		am, forAgents, ok := b.acceptRow(id, m)
		if ok && !forAgents && reader.Kind == rooms.KindAgent {
			// A row of another instance reaches an agent's reads only as
			// the feed delivered it to that agent, or with join.read_all
			// marked as not sent to it.
			am, forAgents = b.deliveredForeign(reader, am)
			if !forAgents && b.readsAll(am) {
				am.Tier, forAgents = tierNotSent, true
			}
		}
		if !ok || !forAgents && (reader.Kind != rooms.KindUser || !foreign) {
			// A row of class past or unverified, whatever tier
			// it carries, is shown to a person on the page (readRoomShown)
			// and to no one else: never to an agent, whichever path reads.
			continue
		}
		if bound && am.Time.Before(joined) {
			if mi, _ := ids.MessageInstance(m.ID); mi != b.chatID.ID() {
				// Another instance's time is its own word: a member may
				// date a row back as far as it likes. Such
				// a row is not shown and ends nothing.
				continue
			}
			// What is older still was said before the reader joined too:
			// there is no page before this one for it. This takes sequence
			// order for time order, which holds for this instance's own
			// rows only (this broker signs a post just before the server
			// numbers it). A row carried over from 1.x may break it (an old
			// time, a new number), but only rooms of two hold such rows,
			// and they have no join bound.
			cut, more = true, false
			continue
		}
		seen[m.ID] = true
		out = append(out, am)
	}
	return roomPage{msgs: out, more: more, oldest: oldest, cut: cut}, nil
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
				left, first = b.roomq().AllRooms(), false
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

// errBadPaging: the chat server said a room has older messages but did not
// page back to them.
var errBadPaging = errors.New("the chat server did not page back")

// lostSet is the ids of posts whose store failed, each kept lostPostTTL
// and at most lostPostsMax of them: a retry of the same key comes soon.
type lostSet struct {
	mu  sync.Mutex
	ids map[string]time.Time
}

const (
	lostPostTTL  = 24 * time.Hour
	lostPostsMax = 4096
)

func (l *lostSet) add(id string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ids == nil {
		l.ids = map[string]time.Time{}
	}
	for k, t := range l.ids {
		if now.Sub(t) >= lostPostTTL || now.Before(t) {
			delete(l.ids, k)
		}
	}
	for len(l.ids) >= lostPostsMax {
		var oldest string
		var at time.Time
		for k, t := range l.ids {
			if oldest == "" || t.Before(at) {
				oldest, at = k, t
			}
		}
		delete(l.ids, oldest)
	}
	l.ids[id] = now
}

func (l *lostSet) has(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.ids[id]
	return ok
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

// sweepPages bounds the pages one room's sweep reads: a room keeps 8 MiB,
// far fewer messages than this many pages hold, so only a server that pages
// for ever reaches it. The rest stays pending: a state decides nothing.
const sweepPages = 256

func (b *Broker) sweepRoom(id string, started time.Time) (n int, err error) {
	if b.recRooms != nil && b.recRooms.noRecord(id) {
		return 0, nil // no record, no row
	}
	ctx, cancel := context.WithTimeout(b.background(), chatCallTimeout)
	defer cancel()
	var before uint64
	for page := 0; ; page++ {
		if page == sweepPages {
			return n, errBadPaging
		}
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
		if !more || len(msgs) == 0 {
			return n, nil
		}
		// A server that says there is more but does not page back (a
		// number 0, the same or a later one) would loop: a breach, stop.
		if msgs[0].Seq == 0 || before != 0 && msgs[0].Seq >= before {
			return n, errBadPaging
		}
		before = msgs[0].Seq
	}
}

// ChatEvent is one line of the events stream: a hint that a room changed.
// It carries ids and the sender's local party, never text.
type ChatEvent struct {
	Kind     string `json:"kind"` // message | delivery | read | state (an agent's state changed)
	Room     string `json:"room"` // the room id
	ID       string `json:"id,omitempty"`
	FromKind string `json:"from_kind,omitempty"` // agent | user | system: who wrote the message or moved the mark
	// Login is the one person a read or delivery event concerns: the
	// reader whose mark moved, or the person who sent the message; ""
	// for an agent's message. The proxy passes such an event to that
	// login only.
	Login string `json:"login,omitempty"`
}

// chatFanout fans the broker's own chat events out to the events streams. A
// subscriber that falls chatFanoutBuffer events behind is dropped; its reader
// reconnects and reads again.
type chatFanout struct {
	mu   sync.Mutex
	subs map[chan ChatEvent]struct{}
}

const chatFanoutBuffer = 64

func (h *chatFanout) subscribe() (<-chan ChatEvent, func()) {
	ch := make(chan ChatEvent, chatFanoutBuffer)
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

// cutFoldPrefix is s without prefix, which s starts with, compared without
// regard to case.
func cutFoldPrefix(s, prefix string) (string, bool) {
	if len(s) < len(prefix) || !strings.EqualFold(s[:len(prefix)], prefix) {
		return s, false
	}
	return s[len(prefix):], true
}
