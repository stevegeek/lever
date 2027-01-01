package broker

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/msgstore"
	"github.com/stevegeek/lever/v2/internal/rooms"
	"github.com/stevegeek/lever/v2/internal/sentledger"
	"github.com/stevegeek/lever/v2/internal/wire"
)

// errUnknownRecipient is the one refusal for a recipient that does not
// exist and for one the caller shares no room with, so a caller cannot
// probe for names.
var errUnknownRecipient = errors.New("unknown recipient")

// msgTarget is a resolved, policy-approved message destination. Every target
// is an agent: there is no broker-routable user inbox.
type msgTarget struct {
	to      string
	project string
	// recipientCN is whom the sent ledger records the message for, and who
	// alone can verify it.
	recipientCN string
	// relayFrom is the sending worker's slug, "" for the manager.
	relayFrom string
	// room is the room that permits the message (b.roomq().Between),
	// "" for a note to oneself. The message is a post in it.
	room string
}

// Lever's message markers. Every message reaches the recipient's pane
// through the broker, whoever wrote the text.
//
// The markers are readable hints, never evidence: anyone whose text reaches
// an agent can type one. The sent ledger decides who wrote a message (the
// first line carries the send's ref for message_verify).
const (
	relayMarkerFormat     = "[lever: relayed from worker %s]"
	directiveNoticeMarker = "[lever: operator directive notice]"
	managerMarker         = "[lever: from the manager]"
	operatorNoteMarker    = "[lever: operator note]"
	// webChatMarkerFormat names the login and the tier the broker derived
	// for a web chat post. message_verify answers both from the ledger
	// kind, never from this line.
	webChatMarkerFormat = "[lever: web chat from %s (%s)]"
)

// markerLike matches what a reader could take for a lever marker, across
// case, spacing, look-alike brackets and letters (lookAlikes), and format
// characters (the joiners U+200C and U+200D included) anywhere in a word,
// so "le<ZWJ>ver" and "lеver" with a Cyrillic letter match as "lever" does.
// It keeps a session readable; it is not a boundary: the ref check is.
var markerLike = regexp.MustCompile(`(?i)[\[［⟦〚][\s` + invisible + `]*` + spread("lever") + `[\s` + invisible + `]*[:：]`)

// invisible is the inside of a character class of what draws as nothing
// between letters: every format character (the joiners included), the
// combining marks (the grapheme joiner and the variation selectors among
// them), the Hangul fillers and the blank braille pattern. Agent relays do
// not pass msgstore's text check, so the neutraliser cannot assume they are
// gone.
const invisible = `\p{Cf}\p{Mn}\x{115F}\x{1160}\x{3164}\x{FFA0}\x{2800}`

// invisibleRune reports a character that draws as nothing: the invisible
// class without the combining marks a written name can need.
func invisibleRune(r rune) bool {
	switch {
	case unicode.Is(unicode.Cf, r), r == 0x034F, r >= 0xFE00 && r <= 0xFE0F,
		r == 0x115F, r == 0x1160, r == 0x3164, r == 0xFFA0, r == 0x2800:
		return true
	}
	return false
}

// lookAlikes is, for each letter of "lever", characters of other scripts and
// styles that read as it: Cyrillic, Greek, Coptic, Cherokee, Lisu,
// Tifinagh, Hebrew and Arabic letters, small capitals, modifier letters,
// Roman numerals, a digit and bars. The case of a letter need not be listed
// (markerLike folds it), nor the mathematical styles (letterClass).
var lookAlikes = map[rune]string{
	'l': "1I|\u0131\u0130\u01C0\u0142\u0269\u026D\u029F\u02E1\u0399\u03B9\u0406\u0456\u04CF\u05C0\u05D5\u05DF\u0627\u13DE\u1D0C\u2113\u2160\u217C\u2223\u23FD\u2C93\u2CD1\u2D4F\uA4E1\uA4F2\uFF29\uFF4C\uFFE8",
	'e': "\u00E8-\u00EB\u0113\u0115\u0117\u0119\u011B\u0205\u0207\u0229\u0247\u025B\u03B5\u0435\u0450\u0451\u0454\u04BD\u04D7\u13AC\u1D07\u1D31\u1D49\u1EB9\u1EBB\u1EBD\u2091\u212E\u212F\u2130\u2147\u22FF\u2D39\uA4F0\uAB32\uFF45",
	'v': "\u028B\u03BD\u0475\u0477\u0667\u06F7\u13D9\u1D20\u1D5B\u1D65\u1E7D\u1E7F\u2174\u2228\u22C1\u2D38\uA4E6\uAB83\uABA9\uFF56",
	'r': "\u0155\u0157\u0159\u0211\u0213\u027C\u027E\u0280\u02B3\u0433\u0491\u0453\u13A1\u13D2\u1D26\u1D63\u1E59\u1E5B\u2C85\uA4E3\uAB47\uAB48\uAB81\uFF52",
}

// letterClass is a character class of r (a lower-case ASCII letter), its
// look-alikes, its circled and squared forms and the 13 mathematical styles
// of its two cases.
func letterClass(r rune) string {
	var b strings.Builder
	b.WriteString(`[` + string(r) + lookAlikes[r])
	i := r - 'a'
	// Parenthesised, circled, squared, and the last two in black.
	for _, base := range []rune{0x249C, 0x24D0, 0x1F130, 0x1F150, 0x1F170} {
		b.WriteRune(base + i)
	}
	for style := range rune(13) {
		b.WriteRune(0x1D400 + 52*style + i)
		b.WriteRune(0x1D400 + 52*style + 26 + i)
	}
	b.WriteString(`]`)
	return b.String()
}

// spread is a pattern for word, each letter in any of its forms
// (letterClass), with any invisible characters between the letters.
func spread(word string) string {
	var b strings.Builder
	for i, r := range word {
		if i > 0 {
			b.WriteString(`[` + invisible + `]*`)
		}
		b.WriteString(letterClass(r))
	}
	return b.String()
}

func neutraliseMarkers(body string) string {
	return markerLike.ReplaceAllString(body, "(quoted lever marker:")
}

func markedBody(marker, ref, text string) string {
	return refLine(marker, ref) + "\n" + neutraliseMarkers(text)
}

// relayedWorkerBody names the worker by its config slug, never request text.
func relayedWorkerBody(slug, ref, body string) string {
	return markedBody(fmt.Sprintf(relayMarkerFormat, slug), ref, body)
}

// resolveMsgTarget applies the messaging policy: the caller is its
// certificate CN, the recipient one of the address forms, and the rooms
// table decides (roomBetween). The error text is the deny reason.
func (b *Broker) resolveMsgTarget(caller, to string) (msgTarget, error) {
	// The caller is a cert CN: a slug alias is not an identity.
	callerCN, callerSlug, isManager, ok := b.identity(caller)
	if !ok || callerCN != caller {
		return msgTarget{}, fmt.Errorf("caller %q is not the manager or a declared worker", caller)
	}
	// A sealed agent learns only about itself: it is in no room.
	if b.sealedAgent(callerCN) {
		return msgTarget{}, errSealedCaller
	}
	relayFrom := ""
	if !isManager {
		relayFrom = callerSlug
	}
	name := to
	// No runtime delivers to a person, so user:* is honoured only when it
	// plainly means the manager; anything else is denied by name. A bare
	// "user:" falls through to the unknown-recipient deny.
	if who, ok := strings.CutPrefix(to, "user:"); ok && who != "" {
		if _, _, toManager, known := b.identity(who); who != "manager" && (!known || !toManager) {
			return msgTarget{}, fmt.Errorf("user-addressed recipient %q is not broker-routable (lever delivers only to agents); message the manager agent instead", to)
		}
		name = b.managerSlug
	} else if rest, ok := strings.CutPrefix(to, "agent:"); ok && rest != "" {
		name = rest
	}
	// One text for an unknown name and for one the caller shares no room
	// with, a sealed agent included: it is in no room.
	cn, slug, _, known := b.identity(name)
	if !known {
		return msgTarget{}, unknownRecipient(to)
	}
	room, err := b.roomBetween(callerSlug, slug)
	if errors.Is(err, rooms.ErrContactOnly) {
		// The caller shares rooms with the recipient, so naming the reason
		// tells it nothing new (plan 3.7).
		return msgTarget{}, fmt.Errorf("recipient %q: %w", to, errContactOnlyRoom)
	}
	if err != nil {
		return msgTarget{}, unknownRecipient(to)
	}
	// The runtime knows the manager by its slug, not its cert CN.
	return msgTarget{to: "agent:" + slug, project: b.instanceProject, relayFrom: relayFrom, recipientCN: cn, room: room}, nil
}

// errContactOnlyRoom refuses a msg send to an agent the caller shares only
// rooms that hold a contact: msg send never picks such a room.
var errContactOnlyRoom = errors.New("the only rooms you share with this agent hold a contact; use chat_send in such a room on purpose")

func unknownRecipient(to string) error {
	return fmt.Errorf("%w %q: no such agent, or none you share a room with", errUnknownRecipient, to)
}

// errSealedCaller refuses every message from an agent whose template sets
// messaging: none.
var errSealedCaller = errors.New("messaging is off for this agent (its template sets messaging: none): it is in no room and may message no one")

// managerAlias is taught to workers instead of the manager's slug or cert CN.
const managerAlias = "user:manager"

const msgRecipientCap = 16

// msgRecipients is resolveMsgTarget's policy read the other way: the
// caller itself when it may write a note to itself, and the agents it
// shares a room with (b.roomq().Peers) that the broker can route to. It
// lists only names the caller can already reach, never request text. nil
// for a caller that is not an identity.
func (b *Broker) msgRecipients(caller string) []string {
	self, ok := b.party(caller)
	if !ok || b.sealedAgent(caller) {
		return nil
	}
	toManager := false
	var agents []string
	if _, err := b.roomBetween(self.Name, self.Name); err == nil && self.Name != b.managerSlug {
		agents = append(agents, self.Name)
	}
	for _, p := range b.roomq().Peers(self) {
		switch {
		case p.Kind != rooms.KindAgent:
		case p.Name == b.managerSlug:
			toManager = true
		default:
			// A spawned agent whose template is gone is in a room with the
			// operator but cannot be sent to (identity).
			if _, _, _, ok := b.identity(p.Name); ok {
				agents = append(agents, p.Name)
			}
		}
	}
	slices.Sort(agents)
	out := []string{}
	switch {
	case self.Name == b.managerSlug:
		out = append(out, "agent:"+b.managerSlug)
	case toManager:
		out = append(out, managerAlias)
	}
	for _, a := range agents {
		out = append(out, "agent:"+a)
	}
	return out
}

func recipientsHint(addrs []string) string {
	if len(addrs) == 0 {
		return ""
	}
	more := ""
	if n := len(addrs) - msgRecipientCap; n > 0 {
		addrs = addrs[:msgRecipientCap]
		more = fmt.Sprintf(" and %d more (`lever-manager msg recipients` lists them all)", n)
	}
	return "; you may send to: " + strings.Join(addrs, ", ") + more
}

// resolveListSubject resolves whose inbox caller may read, as an agent slug:
// the manager its own or that of an agent it shares a room with, a worker
// its own only, and either only while the rooms let it write there
// (roomBetween). The broker's event log holds every agent's events, so the
// subject is what scopes the feed.
func (b *Broker) resolveListSubject(caller, worker string) (string, error) {
	self, ok := b.party(caller)
	if !ok {
		return "", fmt.Errorf("caller %q is not the manager or a declared worker", caller)
	}
	isManager := self.Name == b.managerSlug
	if worker != "" && !isManager {
		return "", fmt.Errorf("a worker may only read its own inbox")
	}
	if b.sealedAgent(caller) {
		return "", errSealedCaller
	}
	if worker == "" {
		if _, err := b.roomBetween(self.Name, self.Name); err != nil {
			return "", fmt.Errorf("this agent shares no room with anyone, so it has no inbox to read")
		}
		return self.Name, nil
	}
	// What a sealed agent sends a hub user lands in its inbox: handing it to
	// the manager would be a message, so a sealed agent (in no room) gets the
	// unknown text too.
	_, slug, _, known := b.identity(worker)
	if !known {
		return "", fmt.Errorf("unknown worker %q", worker)
	}
	if _, err := b.roomBetween(self.Name, slug); err != nil {
		return "", fmt.Errorf("unknown worker %q", worker)
	}
	return slug, nil
}

// eventsForAgent keeps only the events the hub attributes to agentID. An
// event with no agentId is dropped: what cannot be attributed is shown to no
// one.
func eventsForAgent(events []agentrt.Event, agentID string) []agentrt.Event {
	kept := make([]agentrt.Event, 0, len(events))
	for _, e := range events {
		if id, _ := e["agentId"].(string); id != "" && id == agentID {
			kept = append(kept, e)
		}
	}
	return kept
}

// notRunningRefusal returns a named refusal for a recipient that is not
// running, or "" to send: the hub refuses a message in any other phase with
// a bare 409. It is not a boundary: when the phase cannot be read the send
// goes on and the hub decides. The read has its own, shorter bound so a slow
// list leaves time for the send.
func (b *Broker) notRunningRefusal(ctx context.Context, actor, slug string, toManager bool) string {
	refusal, _, _ := b.notRunningCheck(ctx, actor, slug, toManager)
	return refusal
}

// notRunningCheck is notRunningRefusal with the refusal's machine-readable
// reason (ReasonNoRecord or ReasonNotRunning) and the phase, a known label.
func (b *Broker) notRunningCheck(ctx context.Context, actor, slug string, toManager bool) (refusal, reason, phase string) {
	pctx, cancel := context.WithTimeout(ctx, cmp.Or(b.msgPhaseTimeout, msgPhaseTimeoutDefault))
	phase, err := b.phaseOf(pctx, WorkerSpec{Name: slug})
	cancel()
	if err != nil {
		b.audit("msg", actor, "error", "send->agent:"+slug+": phase: "+err.Error()+" (sending without the check)")
		return "", "", ""
	}
	phase = b.messagePhase(slug, phase)
	if phase == agentrt.PhaseRunning {
		return "", "", phase
	}
	return notRunningText(actor, slug, toManager, phase)
}

// notRunningText is the refusal of a send to slug in phase, which is not
// running, with its reason and the phase.
func notRunningText(actor, slug string, toManager bool, phase string) (refusal, reason, label string) {
	switch {
	case phase == phaseQuestion:
		return "a question waits for an answer in the terminal of " + slug + ", which a message would give; answer it there", ReasonNotRunning, phase
	case toManager && phase == "":
		return "the manager has no record; the operator starts it with `lever start`", ReasonNoRecord, phase
	case toManager:
		return "the manager is not running (phase " + phase + "); the operator resumes it with `lever start`", ReasonNotRunning, phase
	case phase == "" && actor == operatorActor:
		return "worker " + slug + " has no record (never started, or purged); start it with `lever worker start " + slug + "`", ReasonNoRecord, phase
	case phase == "":
		return "worker " + slug + " has no record (never started, or purged); start it first: `lever-manager agent start " + slug + " --task \"…\"`", ReasonNoRecord, phase
	case actor == operatorActor:
		return "worker " + slug + " is not running (phase " + phase + "); resume it with `lever worker resume " + slug + "`", ReasonNotRunning, phase
	}
	return "worker " + slug + " is not running (phase " + phase + "); resume it first: `lever-manager agent resume " + slug + "`", ReasonNotRunning, phase
}

const msgPhaseTimeoutDefault = 5 * time.Second

// operatorActor is the audit actor of the host operator's own sends.
const operatorActor = "operator"

// maxMsgRecipientLen bounds the `to` of a send: agent names are at most 63
// bytes (config.nameRE) plus an "agent:"/"user:" prefix.
const maxMsgRecipientLen = 128

func (b *Broker) handleMsgSend(w http.ResponseWriter, r *http.Request) {
	// A revoked agent loses messaging too, or it could keep steering other
	// agents. Fail closed at use time.
	caller, ok := b.requireLiveAgent(w, r, "msg", "")
	if !ok {
		return
	}
	var req wire.MsgSendRequest
	if err := decodeBody(w, r, jailBodyLimit, &req); err != nil {
		b.msgDenyAudit(caller, "body", "bad body")
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	// Agent-chosen: bound it before it is echoed or audited.
	if len(req.To) > maxMsgRecipientLen {
		b.msgDenyAudit(caller, "to", "send: recipient longer than the limit")
		http.Error(w, "recipient is too long", http.StatusBadRequest)
		return
	}
	tgt, rerr := b.resolveMsgTarget(caller, req.To)
	if rerr != nil {
		b.msgDenyAudit(caller, "resolve", "send->"+req.To+": "+rerr.Error())
		http.Error(w, rerr.Error()+recipientsHint(b.msgRecipients(caller)), http.StatusForbidden)
		return
	}
	if !b.runtimeReady(w) {
		return
	}
	slug := strings.TrimPrefix(tgt.to, "agent:")
	if req.Interrupt && !b.mayInterrupt(caller, slug) {
		// An agent-chosen flag: honoured only where the wake rule lets the
		// caller act on the recipient's turn, dropped otherwise.
		// Audited once per caller each 10 minutes, as the other refusals
		// of a send: the flag is the caller's to repeat.
		b.msgDenyAudit(caller, "interrupt", "interrupt agent:"+slug+": only the manager may interrupt, and only a worker it reaches (sent without it)")
		req.Interrupt = false
	}
	if tgt.room != "" {
		b.msgSendRoom(w, r, caller, tgt, slug, req)
		return
	}
	// A note to oneself is in no room: it goes straight to the caller's own
	// pane, which runs, after the text check and the budgets of a post.
	if rf := b.selfNoteBudget(caller, req.Body); rf != nil {
		b.msgDenyAudit(caller, rf.word, "send->"+tgt.to+" (a note to itself): "+rf.word)
		refuse(w, rf.word, rf.note, rf.status)
		return
	}
	kind, compose := sentledger.KindManager, func(ref string) string { return markedBody(managerMarker, ref, req.Body) }
	if tgt.relayFrom != "" {
		kind = sentledger.WorkerKind(tgt.relayFrom)
		compose = func(ref string) string { return relayedWorkerBody(tgt.relayFrom, ref, req.Body) }
	}
	ref, err := b.sendRecorded(r.Context(), tgt.recipientCN, slug, kind, compose, agentrt.MsgOpts{
		To: tgt.to, Interrupt: req.Interrupt, Project: tgt.project,
	})
	if errors.Is(err, errNotRecorded) {
		http.Error(w, "message not sent: "+err.Error(), http.StatusBadGateway)
		return
	}
	if err != nil {
		b.audit("msg", caller, "error", "send->"+req.To+" "+ref+": "+err.Error())
		// Generic wire body: the runtime's error text can echo argv. The detail
		// stays in the audit log.
		http.Error(w, "runtime error", http.StatusBadGateway)
		return
	}
	b.audit("msg", caller, "allow", "send->"+tgt.to+" (a note to itself)", "kind", kind, "ref", ref)
	writeJSON(w, wire.MsgSendResponse{OK: true})
}

// selfNoteBudget checks a note to oneself as a post is checked: its text
// (msgstore.TextReason) and the sender's hourly budgets of an addressed
// post with one delivery, counted under the sender's lock (room "" keys
// its bytes apart from every room's). nil when it may be sent; the counts
// are taken then, whether or not the pane takes the note.
func (b *Broker) selfNoteBudget(caller, text string) *refusal {
	self, ok := b.party(caller)
	if !ok {
		return refuseChat(http.StatusForbidden, ReasonChatNotAllowed, "not a party")
	}
	if word := msgstore.TextReason(text, msgstore.MaxText); word != "" {
		return refuseChat(http.StatusBadRequest, word, "the text is refused: "+word)
	}
	sl := b.lockFor("sender\x00" + self.String())
	sl.Lock()
	defer sl.Unlock()
	now := b.now()
	a := rooms.Addressing{To: []rooms.Party{self}, Deliver: []rooms.Party{self}}
	takes, rf := b.postBudget(self, "", "", a, false, jsonSize(text), now)
	if rf != nil {
		return rf
	}
	for _, t := range takes {
		t.take(now)
	}
	return nil
}

// msgDenyAudit writes the audit line of a refused msg send at most once
// each dropAuditEvery for one caller and cause, with the count of such
// refusals since the start: an agent that sends in a loop must not flood
// the audit log.
func (b *Broker) msgDenyAudit(caller, cause, detail string) {
	if n, ok := b.msgDenials.add(caller+"\x00"+cause, b.now()); ok {
		b.audit("msg", caller, "deny", detail, "count", n)
	}
}

// msgSendRoom is msg send between two agents: a post in the room Between
// gave, addressed to the target by the broker (never parsed from the text),
// on the one post path. Others in that room can read it. The answer comes
// once the post is stored and the target's queue chosen: the in-memory
// queue for a target that runs (the paste follows; a failure is the queue
// notice), the disk queue for one that does not.
func (b *Broker) msgSendRoom(w http.ResponseWriter, r *http.Request, caller string, tgt msgTarget, slug string, req wire.MsgSendRequest) {
	self, ok := b.party(caller)
	if !ok {
		refuse(w, ReasonChatNotAllowed, "not a party", http.StatusForbidden)
		return
	}
	to := rooms.Agent(slug)
	res, rf := b.postRoom(r.Context(), self, tgt.room, req.Body, "", postOpts{to: &to, wake: req.Wake, interrupt: req.Interrupt})
	if rf == refusedOff {
		// Every message between agents is a post on the chat server: with
		// chat off, nothing is sent (plan 1.6, chat fails closed).
		rf = refuseChat(http.StatusServiceUnavailable, ReasonChatUnavailable,
			"chat is unavailable, and messages between agents travel through chat: nothing was sent; try again later, or tell the operator (`lever doctor` names why)")
	}
	if rf != nil {
		b.msgDenyAudit(caller, rf.word, "send->"+tgt.to+": "+rf.word)
		refuse(w, rf.word, rf.note, rf.status)
		return
	}
	q := res.queued
	switch st := res.States[slug]; {
	case st == msgstore.StatePending:
		writeJSON(w, wire.MsgSendResponse{OK: true})
	case st == msgstore.StateQueued:
		writeJSON(w, wire.MsgSendResponse{OK: true, Queued: true, Waiting: q.waiting, Phase: phaseToken(q.phase), Waking: q.waking, Note: q.note})
	case errors.Is(q.err, errNotRecorded):
		http.Error(w, "message not sent: "+errNotRecorded.Error(), http.StatusBadGateway)
	case q.err != nil:
		// The target is not running and its queue could not take the
		// message: the answer it always had. The message stays in the room,
		// marked failed for the target.
		refusal, reason, phase := notRunningText(caller, slug, slug == b.managerSlug, q.phase)
		status, audited := http.StatusConflict, refusal
		if !errors.Is(q.err, errQueueOff) {
			refusal, audited = b.queueRefusal(caller, refusal, q.err)
			reason = ReasonQueueFull
			if !errors.As(q.err, new(*queueFullError)) {
				reason, status = ReasonRuntimeError, http.StatusInternalServerError
			}
		}
		b.audit("msg", caller, "deny", "send->"+tgt.to+": "+audited)
		refusePhase(w, reason, phase, refusal, status)
	default:
		refuse(w, ReasonRuntimeError, "message stored as "+res.Msg.ID+" but not delivered to "+slug+" ("+st+")", http.StatusConflict)
	}
}

// handleMsgRecipients is uncapped: the config bounds it.
func (b *Broker) handleMsgRecipients(w http.ResponseWriter, r *http.Request) {
	caller, ok := b.requireLiveAgent(w, r, "msg", "")
	if !ok {
		return
	}
	if b.sealedAgent(caller) {
		b.audit("msg", caller, "deny", "recipients: sealed")
		http.Error(w, errSealedCaller.Error(), http.StatusForbidden)
		return
	}
	addrs := b.msgRecipients(caller)
	if addrs == nil {
		b.audit("msg", caller, "deny", "recipients: not the manager or a declared worker")
		http.Error(w, fmt.Sprintf("caller %q is not the manager or a declared worker", caller), http.StatusForbidden)
		return
	}
	b.audit("msg", caller, "allow", "recipients")
	writeJSON(w, wire.MsgRecipientsResponse{Recipients: addrs})
}

func (b *Broker) handleMsgList(w http.ResponseWriter, r *http.Request) {
	caller, ok := b.requireLiveAgent(w, r, "msg", "")
	if !ok {
		return
	}
	var req wire.MsgListRequest
	if err := decodeBody(w, r, jailBodyLimit, &req); err != nil {
		b.audit("msg", caller, "deny", "bad body")
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if len(req.Worker) > maxMsgRecipientLen {
		b.audit("msg", caller, "deny", "list: worker name longer than the limit")
		http.Error(w, "worker name is too long", http.StatusBadRequest)
		return
	}
	subject, rerr := b.resolveListSubject(caller, req.Worker)
	if rerr != nil {
		b.audit("msg", caller, "deny", "list "+req.Worker+": "+rerr.Error())
		http.Error(w, rerr.Error(), http.StatusForbidden)
		return
	}
	if !b.runtimeReady(w) {
		return
	}
	// Every agent's events, the manager's included, are in the broker's
	// event log, attributed to its record id; an unread read moves the
	// caller's cursor. A deleted agent's last record is still read (see
	// listedEvents). Without the log there is no answer.
	if !b.eventLogWired() {
		b.audit("msg", caller, "error", "list: the event log is not wired")
		http.Error(w, "inbox unavailable", http.StatusBadGateway)
		return
	}
	events, err := b.listedEvents(subject, caller, !req.All)
	if err != nil {
		b.audit("msg", caller, "error", "list "+subject+": "+err.Error())
		http.Error(w, "inbox unavailable", http.StatusBadGateway)
		return
	}
	b.audit("msg", caller, "allow", "list "+subject)
	for i, e := range events {
		events[i] = workerReportedEvent(e)
	}
	writeJSON(w, wire.MsgListResponse[agentrt.Event]{Events: events})
}

// maxLoggedEventsAnswer bounds the event log events of one /msg/list
// answer: an unread read answers the oldest unread ones (the rest stay
// unread), any other read the newest.
const maxLoggedEventsAnswer = 200

// listedEvents are subject's logged events for reader. The record subject
// last had before this one (the one its newest DELETED names) is read too,
// so a deleted or recycled agent's last events, its DELETED among them,
// still reach a reader: an unread read answers that record's unread events
// before the current record's; any other read answers the current record's,
// or the old record's when there is no current one.
func (b *Broker) listedEvents(subject, reader string, unread bool) ([]agentrt.Event, error) {
	id, _, _ := b.activity.Record(subject)
	old, err := b.events.LastDeleted(subject)
	if err != nil {
		return nil, err
	}
	if old == id {
		old = ""
	}
	if !unread {
		if id == "" {
			id = old
		}
		return b.events.ForLimit(id, reader, false, maxLoggedEventsAnswer)
	}
	events, err := b.events.ForLimit(old, reader, true, maxLoggedEventsAnswer)
	if err != nil {
		return nil, err
	}
	if left := maxLoggedEventsAnswer - len(events); left > 0 && id != "" {
		more, err := b.events.ForLimit(id, reader, true, left)
		if err != nil {
			return nil, err
		}
		events = append(events, more...)
	}
	return events, nil
}

// workerReportedEvent marks an event the agent reported as its own text
// (agentrt.WorkerReported). Lever's own events (DELETED, ERROR,
// DELIVERY_FAILED and the like, source lever) are Lever's statements and
// are left unmarked.
func workerReportedEvent(e agentrt.Event) agentrt.Event {
	if src, _ := e["source"].(string); src == EventSourceLever {
		return e
	}
	return agentrt.WorkerReported(e)
}

// managerMayReach reports whether the manager may message, drive or read
// the inbox of name: a config worker, or a spawned agent the manager spawned
// from a template that still lets the manager spawn. A template whose
// spawners dropped the manager may since have been given wider grants, so
// its agents are the operator's alone.
func (b *Broker) managerMayReach(name string) bool {
	rec, spawned := b.workers.record(name)
	if !spawned {
		return true
	}
	t, ok := b.workers.template(rec.Template)
	return rec.CreatedBy == b.manager && ok && t.ManagerMay
}
