package broker

// The feed of rooms with other instances, on records: every
// 5 s it reads the new rows of each room whose record has another member
// instance (an own room made on the page with another instance, an own
// remote/ room, a room of another owner this instance joined or is
// shown), and checks each row of another instance against the room's
// record (verifyMessage). The page hears of every row a person may see; a row reaches an agent only when
// all of these hold:
//
//   - its class is current (the sender's key is its instance's current
//     pin, in an open key span) and the sender's party span is open now
//     (SpanOpen): unverified and past rows are page-only, whatever tier
//     they carry;
//   - it is a plain message (not a system row, not an import) addressed to
//     an agent of this instance whose span in the record is open and who
//     is a member of the room here (May: in a room of another owner, an
//     agent join.agents allows);
//   - its signed time is within sharedMaxSkew of this broker's clock, its
//     id was not seen before (firstSight, and the sent ledger across a
//     restart), and its sender is under its rate, a message to n agents
//     counting n times (a pinned operator has its own window, others share their
//     instance's, at most sharedPeerLogins people of one instance an hour);
//   - a row counted as this instance's operator's (countsAsOperator: the
//     pin's join.operators, in a joined room of that owner or this
//     instance's remote/ room with it) has its id taken by the operator
//     record (sharedseen.go) first; one the record cannot take is
//     information.
//
// In a remote/ room an operator's message to a stopped agent is queued as
// a local operator's is, with ledger kind remote:<instance>/<login>, and
// wakes the agent only with join.wake; a row this broker first sees older
// than sharedMaxSkew gets the state expired, which the sender's page
// offers to retry. Any other row of another instance is information: it is
// pasted to a running agent only, never queued, never a wake. One the
// running agent cannot take now waits in memory (heldrows.go). Every
// delivery is in the sent ledger, which is how chat_history shows it.

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/chatserver"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/mention"
	"github.com/stevegeek/lever/v2/internal/msgstore"
	"github.com/stevegeek/lever/v2/internal/rooms"
	"github.com/stevegeek/lever/v2/internal/sentledger"
)

// runRoomsFeed polls the rooms with other instances until the broker's
// background work ends.
func (b *Broker) runRoomsFeed() {
	defer b.recJob.Done()
	t := time.NewTicker(sharedPollEvery)
	defer t.Stop()
	for {
		if b.chatOn() == nil {
			b.roomsFeedPass(b.background())
		}
		select {
		case <-b.recStop:
			return
		case <-b.background().Done():
			return
		case <-t.C:
		}
	}
}

// feedRoom is one room of the feed: its local key, id and record.
type feedRoom struct {
	key, id string
	rec     *identity.Record
}

// feedRooms is every room this broker answers for whose record has a
// member instance other than this one with an open span.
func (r *recordRooms) feedRooms() []feedRoom {
	var out []feedRoom
	seen := map[string]bool{}
	for _, key := range r.AllRooms() {
		id := r.b.roomID(key)
		if seen[id] {
			continue
		}
		seen[id] = true
		rec, err := r.record(id)
		if err != nil || rec == nil || rec.Deleted {
			continue
		}
		if slices.ContainsFunc(rec.OpenInstances(), func(i string) bool { return i != r.cfg.Self }) {
			out = append(out, feedRoom{key: key, id: id, rec: rec})
		}
	}
	return out
}

// roomsFeedPass reads each feed room's new rows once.
func (b *Broker) roomsFeedPass(ctx context.Context) {
	f := &b.shared
	live := map[string]bool{}
	b.retryHeld()
	for _, fr := range b.recRooms.feedRooms() {
		live[fr.id] = true
		b.pollRecordRoom(ctx, fr)
	}
	// A room that left the feed has its first look again if it returns,
	// and its counts go with it.
	f.mu.Lock()
	for k := range f.cursor {
		if !live[strings.TrimPrefix(k, feedEpochPrefix)] {
			delete(f.cursor, k)
		}
	}
	maps.DeleteFunc(f.lastPoll, func(id string, _ time.Time) bool { return !live[id] })
	maps.DeleteFunc(f.dropped, func(id string, _ map[string]uint64) bool { return !live[id] })
	maps.DeleteFunc(f.delivered, func(id string, _ uint64) bool { return !live[id] })
	f.mu.Unlock()
}

// feedEpochPrefix keys, in the feed's cursor map, the numbering (epoch) a
// room's cursor is in: feedEpochPrefix + id. No
// room id holds a NUL, so no key of a cursor is one.
const feedEpochPrefix = "\x00epoch:"

// historyPager is a chat client that answers a page with its epoch
// (chatclient.Client.HistoryPage). A client that does not (a test fake)
// gives epoch 0: the cursor is then never reset.
type historyPager interface {
	HistoryPage(ctx context.Context, room string, before, after uint64, limit int) (chatserver.Page, error)
}

// feedHistory is one page of room and the numbering its numbers are in
// (0: not known).
func (b *Broker) feedHistory(ctx context.Context, room string, before, after uint64, limit int) ([]msgstore.Message, bool, uint64, error) {
	if hp, ok := b.chat.(historyPager); ok {
		p, err := hp.HistoryPage(ctx, room, before, after, limit)
		return p.Messages, p.More, p.Epoch, err
	}
	msgs, more, err := b.chat.History(ctx, room, before, after, limit)
	return msgs, more, 0, err
}

const (
	// feedCatchupPages bounds the pages of rows the first look at a room
	// reads back from its top; feedCatchupAge how old a row it reads.
	// Older rows, or rows beyond the pages, get no state from here.
	feedCatchupPages = 4
	feedCatchupAge   = identity.RecordMaxAge
)

// pollRecordRoom reads the rows of one room after its cursor. The cursor
// is in memory: at the first look at a room (this broker's start, or the
// room entering the feed) the rows under the top, back to
// feedCatchupAge and at most feedCatchupPages pages, are looked at once
// as a catch-up (handleRecordRow): a row posted while this broker was down
// or before the join pass saw the room is delivered when it is still
// within the skew, and otherwise gets the expired state, so the sender's
// page offers a retry. A row already holding a state for
// an agent was handled before and is left.
func (b *Broker) pollRecordRoom(ctx context.Context, fr feedRoom) {
	f := &b.shared
	pctx, cancel := context.WithTimeout(ctx, chatCallTimeout)
	defer cancel()
	f.mu.Lock()
	cur, started := f.cursor[fr.id]
	epoch := f.cursor[feedEpochPrefix+fr.id]
	f.mu.Unlock()
	if !started {
		b.firstLookAt(ctx, pctx, fr)
		return
	}
	for range 4 { // a few pages a pass; the rest next time
		msgs, more, got, err := b.feedHistory(pctx, fr.id, 0, cur, sharedPage)
		if err != nil {
			return
		}
		if got != 0 && epoch != 0 && got != epoch {
			// The room was numbered again (this instance removed and
			// added, or the room deleted and made again): the cursor
			// means nothing there. Look at it as for the first time; rows
			// handled before keep their states and are left.
			b.firstLookAt(ctx, pctx, fr)
			return
		}
		if got != 0 && epoch == 0 {
			epoch = got
			f.mu.Lock()
			if f.cursor != nil {
				f.cursor[feedEpochPrefix+fr.id] = got
			}
			f.mu.Unlock()
		}
		slices.SortFunc(msgs, func(a, c msgstore.Message) int { return cmp.Compare(a.Seq, c.Seq) })
		for _, m := range msgs {
			if m.Seq <= cur {
				continue // a server that repeats itself
			}
			if missed := m.Seq - cur - 1; missed > 0 {
				b.countMissed(fr, missed)
			}
			cur = m.Seq
			b.handleRecordRow(ctx, fr, m, false)
		}
		f.mu.Lock()
		f.cursor[fr.id] = cur
		if f.lastPoll == nil {
			f.lastPoll = map[string]time.Time{}
		}
		f.lastPoll[fr.id] = b.now()
		f.mu.Unlock()
		if !more || len(msgs) == 0 {
			return
		}
	}
}

// FeedMissed is the word the feed counts skipped numbers of a room under, in
// ChatDroppedResponse.Feed: rows this broker never saw between two it read.
// The room rotated them out before the feed came to them, the server left
// them out, or they are dated outside what this instance may read.
const FeedMissed = "missed"

// countMissed counts n numbers of fr's room the feed did not see.
func (b *Broker) countMissed(fr feedRoom, n uint64) {
	b.shared.dropN(fr.id, FeedMissed, n)
	b.feedAudit(fr.id, FeedMissed, "room "+b.roomName(fr.key)+": messages between two that were read are not on the chat server", "missed", n)
}

// firstLookAt is the first look at fr (pollRecordRoom): its catch-up
// rows are handled, and the cursor is set to the top in the numbering the
// look read.
func (b *Broker) firstLookAt(ctx, pctx context.Context, fr feedRoom) {
	f := &b.shared
	top, epoch, rows, err := b.firstLook(pctx, fr.id)
	if err != nil {
		return
	}
	for _, m := range rows {
		b.handleRecordRow(ctx, fr, m, true)
	}
	f.mu.Lock()
	if f.cursor == nil {
		f.cursor = map[string]uint64{}
	}
	f.cursor[fr.id] = top
	if epoch != 0 {
		f.cursor[feedEpochPrefix+fr.id] = epoch
	} else {
		delete(f.cursor, feedEpochPrefix+fr.id)
	}
	f.mu.Unlock()
}

// firstLook is the room's top row number, the numbering it is in (0: not
// known) and its rows under it that the catch-up looks at, oldest first:
// read back from the top, newer than feedCatchupAge, at most
// feedCatchupPages pages. A page in another numbering than the first
// ends the look there.
func (b *Broker) firstLook(ctx context.Context, id string) (uint64, uint64, []msgstore.Message, error) {
	var top, before, epoch uint64
	var rows []msgstore.Message
	oldest := b.now().Add(-feedCatchupAge)
	for i := range feedCatchupPages {
		msgs, more, got, err := b.feedHistory(ctx, id, before, 0, sharedPage)
		if err != nil {
			return 0, 0, nil, err
		}
		if i == 0 {
			epoch = got
		} else if got != epoch {
			break
		}
		stop := !more || len(msgs) == 0
		for _, m := range msgs {
			top = max(top, m.Seq)
			if m.Seq == 0 || m.Time.Before(oldest) {
				stop = true
				continue
			}
			if before == 0 || m.Seq < before {
				before = m.Seq
			}
			rows = append(rows, m)
		}
		if stop || before <= 1 {
			break
		}
	}
	slices.SortFunc(rows, func(a, c msgstore.Message) int { return cmp.Compare(a.Seq, c.Seq) })
	return top, epoch, rows, nil
}

// handled reports a delivery state the feed wrote: anything but none or
// the pending the row was posted with.
func handled(state string) bool { return state != "" && state != msgstore.StatePending }

// feedBound is the read bound of the own agent q in the feed room: the
// start of its open span (in a room of another owner, the later of that
// and when this instance first saw the span) and the agent's own bound
// (readBound). A row at or before it is not for q.
func (b *Broker) feedBound(fr feedRoom, rec *identity.Record, q rooms.Party) time.Time {
	r := b.recRooms
	bound := b.readBound(q.Name, fr.key)
	later := func(t time.Time) {
		if t.After(bound) {
			bound = t
		}
	}
	if isJoinedKey(fr.key) {
		later(r.joinedBound(fr.key, q))
		return bound
	}
	for _, sp := range rec.PartySpans(r.idParty(q)) {
		if sp.Open() {
			later(sp.Since)
		}
	}
	return bound
}

// handleRecordRow applies every check of the file comment to one row of
// another instance, and delivers it to the agents of this instance it
// names. Whatever fails is counted, never delivered.
//
// catchup is a row of the first look at the room (pollRecordRoom): it is
// announced to the page only within sharedMaxSkew (a room's first message
// comes before the first look at the room); an agent for which the row already holds a
// state other than pending is left; and a row to an agent from before its
// read bound gets the expired state and is never delivered.
func (b *Broker) handleRecordRow(ctx context.Context, fr feedRoom, m msgstore.Message, catchup bool) {
	f := &b.shared
	r := b.recRooms
	self := r.cfg.Self
	inst, ok := ids.MessageInstance(m.ID)
	if !ok {
		f.drop(fr.id, "id")
		return
	}
	if inst == self {
		return // this instance's own row: delivered when it was posted
	}
	// The record as it is now (a change since the pass began counts).
	rec, err := r.record(fr.id)
	if err != nil || rec == nil {
		f.drop(fr.id, "no record")
		return
	}
	now := b.now()
	v := verifyMessage(rec, r.trustNow(), m, now)
	if !v.shown() {
		f.drop(fr.id, "dropped: "+v.Why)
		return
	}
	// A person may read it on the page: the page hears of it once.
	if (!catchup || now.Sub(m.Time) <= sharedMaxSkew) && f.firstAnnounce(m.ID, now) {
		b.publishChat(ChatEvent{Kind: "message", Room: fr.id, ID: m.ID, FromKind: "remote"})
	}
	switch {
	case v.Class != identity.ClassCurrent:
		f.drop(fr.id, v.Class.String()) // page-only, never for an agent
		return
	case v.System || m.Kind != msgstore.KindMsg:
		return
	case !v.SpanOpen:
		f.drop(fr.id, "sender left")
		return
	}
	from := v.From
	// The agents of this instance it names, open in the record and members
	// of the room here.
	var to []rooms.Party
	for _, t := range m.To {
		p, ok := ids.ParseParty(t)
		if !ok || p.Kind != ids.KindAgent || p.Instance != self || !rec.PartyOpen(p) {
			continue
		}
		q := rooms.Agent(p.Name)
		if r.May(q, rooms.Post, fr.key) && !slices.Contains(to, q) {
			to = append(to, q)
		}
	}
	// The read bound holds on both paths: a live row dated
	// before it, inside the skew, is not for q either.
	var keep []rooms.Party
	for _, q := range to {
		switch {
		case catchup && handled(m.States[r.idParty(q).String()]):
			// Handled before this look: the feed writes a state for every
			// row to an agent it handles (a queued one is in the persisted
			// queue). A state is the server's word and only ever keeps a row
			// back, which a server can do anyway; that a row was not
			// delivered is never read from it (deliveredBefore).
		case !m.Time.After(b.feedBound(fr, rec, q)):
			f.drop(fr.id, "before the reader's bound")
			if !handled(m.States[r.idParty(q).String()]) {
				b.setState(fr.id, m.ID, rooms.Party{}, q, msgstore.StateExpired)
			}
		default:
			keep = append(keep, q)
		}
	}
	to = keep
	if len(to) == 0 {
		return // not for an agent here: read on the page, not delivered
	}
	operator := from.Kind == ids.KindUser && r.countsAsOperator(rec, inst, from.Name)
	_, remoteWith, remoteRoom := r.remoteOf(fr.id)
	queues := operator && remoteRoom && remoteWith == inst
	if now.Sub(m.Time) > sharedMaxSkew || m.Time.Sub(now) > sharedMaxSkew {
		// Too old (or new) to deliver as new: the sender's page shows it
		// expired and offers a retry, which is a new message.
		// The row's own states say whether it was marked: a stale row
		// never enters the seen set, so a flood of old rows cannot push
		// out the ids that were delivered.
		f.drop(fr.id, "stale")
		for _, q := range to {
			if !handled(m.States[r.idParty(q).String()]) {
				b.setState(fr.id, m.ID, rooms.Party{}, q, msgstore.StateExpired)
			}
		}
		return
	}
	name := b.roomName(fr.key)
	switch f.firstSight(m.ID, now) {
	case sightRepeat:
		f.drop(fr.id, "repeat")
		return
	case sightFull:
		f.drop(fr.id, "too many recent messages")
		b.feedAudit(fr.id, "seen set full", "room "+name+": too many messages of the last 20 minutes to tell a repeat; dropped", "instance", inst)
		return
	}
	// An agent whose sent ledger cannot be read gets nothing: whether it had
	// the message is not known. The sender's page shows it failed.
	unread := false
	to = slices.DeleteFunc(to, func(q rooms.Party) bool {
		before, err := b.deliveredBefore(q, m.ID)
		if err != nil {
			unread = true
			b.setState(fr.id, m.ID, rooms.Party{}, q, msgstore.StateFailed)
			b.feedAudit(fr.id, "sent ledger unreadable", "room "+name+": the sent ledger of "+q.Name+" cannot be read; not delivered", "instance", inst)
		}
		return before || err != nil
	})
	if len(to) == 0 {
		if unread {
			f.drop(fr.id, "sent ledger unreadable")
		} else {
			f.drop(fr.id, "repeat")
		}
		return
	}
	// A row dropped for a rate leaves the seen set:
	// it was not delivered, and a flood of such rows must not push out the
	// ids that were.
	overRate := func(why string) {
		f.unsee(m.ID)
		f.drop(fr.id, "rate")
		b.feedAudit(fr.id, why, "room "+name+": "+why+"; dropped", "instance", inst)
		if catchup {
			// More may have waited for an agent than one look takes.
			for _, q := range to {
				b.setState(fr.id, m.ID, rooms.Party{}, q, msgstore.StateFailed)
			}
		}
	}
	switch {
	case operator && !f.operatorOK(inst, from.Name, len(m.Text), len(to), now):
		overRate("over the operator's rate")
		return
	case operator:
		switch b.operatorAdmit(m.ID, m.Time) {
		case seenRepeat:
			f.drop(fr.id, "repeat")
			// One that waited in memory when this broker stopped (heldrows.go):
			// its sender sees that it did not arrive.
			for _, q := range to {
				if !handled(m.States[r.idParty(q).String()]) && (b.queue == nil || !b.queue.holds(q.Name, m.ID)) {
					b.setState(fr.id, m.ID, rooms.Party{}, q, msgstore.StateFailed)
				}
			}
			return
		case seenNot:
			// Delivered as information without the instance's rate or the
			// login bound: the operator's own window above already applied
			// to it.
			operator, queues = false, false
			b.feedAudit(fr.id, "operator record full", "room "+name+": the operator record cannot take a row; delivered as information", "instance", inst)
		}
	case !f.peerOK(inst, len(m.Text), len(to), now):
		overRate("over the sender instance's rate")
		return
	case from.Kind == ids.KindUser && !f.loginOK(inst, from.Name, now):
		f.unsee(m.ID)
		f.drop(fr.id, "too many different people")
		return
	}
	for _, q := range to {
		row := &foreignRow{fr: fr, inst: inst, from: from, operator: operator, queues: queues, m: m, to: q}
		if len(m.Files) == 0 {
			b.deliverOrHold(ctx, row)
			continue
		}
		// Files take their time: the feed goes on without waiting.
		b.webQueue.jobs.Add(1)
		go func() {
			defer b.webQueue.jobs.Done()
			b.deliverOrHold(b.background(), row)
		}()
	}
}

// remoteOperatorMarker is the envelope's first line of a pinned operator's
// message in a remote/ room.
func (b *Broker) remoteOperatorMarker(key, inst, login string) string {
	return "[lever: room " + b.roomName(key) + " from operator " + markerLogin(login) + " of instance " +
		instanceDigits(inst) + " " + b.recRooms.pins.name(inst) + "]"
}

// markerLogin is a login of another instance as an envelope's marker shows
// it: boundedLogin, with no bracket that could close or open a marker
// (ValidLogin allows brackets).
func markerLogin(login string) string {
	return strings.Map(func(r rune) rune {
		if r == '[' || r == ']' {
			return '_'
		}
		return r
	}, boundedLogin(login))
}

// deliverRemoteOperator delivers a pinned operator's message in this
// instance's remote/ room with that instance as a local operator's post is
// (deliverRoom): pasted now to a running agent, else queued with ledger
// kind remote:<instance>/<login>, and woken only with join.wake. True is
// deliverForeign's.
func (b *Broker) deliverRemoteOperator(ctx context.Context, r *foreignRow) (again bool) {
	fr, inst, login, m, to := r.fr, r.inst, r.from.Name, r.m, r.to
	kind := sentledger.RemotePersonKind(inst, login, true)
	cn, slug, _, ok := b.identity(to.Name)
	if kind == "" || !ok {
		b.setState(fr.id, m.ID, rooms.Party{}, to, msgstore.StateFailed)
		return false
	}
	phase := b.phases([]rooms.Party{to})[to.Name]
	if phase == agentrt.PhaseRunning && b.queue != nil && b.queue.count(slug) > 0 {
		// Behind the ones that wait already.
		b.queueRemoteOperator(fr, inst, login, m, to, cn, slug, phase)
		b.afterResume(slug)
		return false
	}
	if phase == agentrt.PhaseRunning {
		return b.deliverForeign(ctx, r, func() { b.queueRemoteOperator(fr, inst, login, m, to, cn, slug, phaseQuestion) })
	}
	b.queueRemoteOperator(fr, inst, login, m, to, cn, slug, phase)
	return false
}

// queueRemoteOperator is deliverRemoteOperator's queue.
func (b *Broker) queueRemoteOperator(fr feedRoom, inst, login string, m msgstore.Message, to rooms.Party, cn, slug, phase string) {
	kind := sentledger.RemotePersonKind(inst, login, true)
	marker := b.remoteOperatorMarker(fr.key, inst, login)
	waker := ""
	if b.recRooms.joins[inst].Wake {
		waker = operatorActor
	}
	post := sentledger.Post{MsgID: m.ID, Room: b.roomName(fr.key), RoomID: fr.id}
	_, err := b.enqueue(b.background(), queuedSend{caller: kind, to: to.String(), recipientCN: cn, slug: slug,
		kind: kind, phase: phase, body: m.Text, waker: waker, wake: waker != "",
		room: &queuedRoom{Room: fr.key, MsgID: m.ID, Seq: m.Seq, From: kind, Tier: rooms.TierOperator, Marker: marker, Post: post, Time: m.Time, Files: m.Files}})
	if err != nil {
		b.audit("chat", "lever", "error", "room "+b.roomName(fr.key)+": queue "+m.ID+" to "+to.Name+": "+err.Error(), "delivery", msgstore.StateFailed)
		b.setState(fr.id, m.ID, rooms.Party{}, to, msgstore.StateFailed)
		return
	}
	b.setState(fr.id, m.ID, rooms.Party{}, to, msgstore.StateQueued)
}

// remoteQueuedAllowed is queuedStillAllowed for a pinned operator's queued
// message (from is its remote kind): the room is still this instance's
// remote/ room with that instance, the recipient still its agent, and the
// login still one join.operators lists.
func (b *Broker) remoteQueuedAllowed(m queuedMsg, from string) string {
	inst, login, operator, ok := sentledger.ParseRemotePersonKind(from)
	r := b.recRooms
	if !ok || !operator || r == nil || m.Kind != from || m.Room.Tier != rooms.TierOperator {
		return "it is not a message lever queued"
	}
	agent, with, ok := r.remoteOf(m.Room.Room)
	if !ok || with != inst || agent != m.Slug {
		return "the room is no longer this agent's room with that instance"
	}
	rec, err := r.record(m.Room.Room)
	if err != nil || rec == nil || !r.countsAsOperator(rec, inst, login) ||
		!rec.PartyOpen(ids.Party{Kind: ids.KindUser, Instance: inst, Name: strings.ToLower(login)}) {
		return "the sender no longer counts as this instance's operator in the room"
	}
	return ""
}

// multiRoom is the room's id and whether other instances take part in it:
// its record has another member instance with an open span.
func (b *Broker) multiRoom(room string) (string, bool) {
	if b.recRooms == nil {
		return "", false
	}
	id := b.roomID(room)
	rec, err := b.recRooms.record(id)
	if err != nil || rec == nil || rec.Deleted {
		return id, false
	}
	return id, slices.ContainsFunc(rec.OpenInstances(), func(i string) bool { return i != b.recRooms.cfg.Self })
}

// recordOthers is the open agents of each member instance of the room id
// other than this one, from its record: who a post there may address.
// known is false when the room has no record here.
func (r *recordRooms) recordOthers(id string) (map[string][]string, bool) {
	rec, err := r.record(id)
	if err != nil || rec == nil || rec.Deleted {
		return nil, false
	}
	return r.otherInstances(rec), true
}

// recordRecipients is the agents of the other member instances of the
// room id: a whole-room post's addressees there, each starting pending.
func (r *recordRooms) recordRecipients(id string) ([]string, bool) {
	others, ok := r.recordOthers(id)
	if !ok {
		return nil, false
	}
	var out []string
	for _, inst := range slices.Sorted(maps.Keys(others)) {
		for _, a := range others[inst] {
			out = append(out, ids.Party{Kind: ids.KindAgent, Instance: inst, Name: a}.String())
		}
	}
	return out, true
}

// recordForeign resolves the mentions @agent@instance of a post in the
// room id, and @person@instance (foreignPeople), to their parties (an
// unlisted @x@y is refused).
// The instance is named by the local name this instance's config gives
// its pin, or by its id's digits (instanceDigits): never by a word of the
// other instance or the server. The agent or person must have an open span in the
// room's record.
func (r *recordRooms) recordForeign(id string, named []mention.Foreign) (parties []string, refusal string, known bool) {
	others, ok := r.recordOthers(id)
	if !ok {
		return nil, "", false
	}
	var options []string
	for inst, agents := range others {
		for _, a := range agents {
			options = append(options, boundedLogin(a)+"@"+boundedLogin(r.pins.name(inst)))
		}
	}
	var people []foreignPerson
	if rec, err := r.record(id); err == nil && rec != nil {
		people = r.foreignPeople(rec)
	}
	for _, p := range people {
		options = append(options, p.handle+"@"+boundedLogin(r.pins.name(p.inst)))
	}
	slices.Sort(options)
	list := func() string {
		if len(options) == 0 {
			return "no other member instance has an agent or a person here"
		}
		if len(options) > 12 {
			options = append(options[:12], "...")
		}
		return "name one of: " + strings.Join(options, ", ")
	}
	seen := map[string]bool{}
	for _, q := range named {
		var match []string
		for inst := range others {
			if strings.EqualFold(r.pins.name(inst), q.Instance) || strings.EqualFold(instanceDigits(inst), q.Instance) {
				match = append(match, inst)
			}
		}
		switch {
		case len(match) == 0:
			return nil, "no member instance of this room is called " + boundedLogin(q.Instance) + "; " + list(), true
		case len(match) > 1:
			return nil, "two member instances of this room are called " + boundedLogin(q.Instance) + "; name it by its id's digits", true
		}
		inst := match[0]
		var p string
		if i := slices.IndexFunc(others[inst], func(a string) bool { return strings.EqualFold(a, q.Agent) }); i >= 0 {
			p = ids.Party{Kind: ids.KindAgent, Instance: inst, Name: others[inst][i]}.String()
		} else if i := slices.IndexFunc(people, func(w foreignPerson) bool { return w.inst == inst && strings.EqualFold(w.handle, q.Agent) }); i >= 0 {
			p = people[i].party()
		} else {
			return nil, "nobody called " + boundedLogin(q.Agent) + " of " + boundedLogin(q.Instance) + " is in this room; " + list(), true
		}
		if !seen[p] {
			seen[p] = true
			parties = append(parties, p)
		}
	}
	return parties, "", true
}

// othersIn reports whether other instances take part in the room key.
func (b *Broker) othersIn(room string) bool {
	_, ok := b.multiRoom(room)
	return ok
}

// deliveredForeign is a row of another instance in its local form (a
// remote sender, class current) as the agent reader may read it: only when
// the sent ledger records its delivery to that agent, ended done (a send
// begun and failed is no delivery), with the tier the
// delivery used (operator for a pinned operator's, else none: the
// information it was delivered as). false for any other row.
func (b *Broker) deliveredForeign(reader rooms.Party, m msgstore.Message) (msgstore.Message, bool) {
	if b.recRooms == nil || reader.Kind != rooms.KindAgent || m.Tier != "" {
		return m, false
	}
	_, _, agent := sentledger.ParseRemoteKind(m.From)
	_, _, _, person := sentledger.ParseRemotePersonKind(m.From)
	if !agent && !person {
		return m, false
	}
	cn, _, _, ok := b.identity(reader.Name)
	if !ok {
		return m, false
	}
	l, err := b.sent.get(b.now())
	if err != nil {
		return m, false
	}
	s, found, err := l.ByMessage(cn, m.ID)
	if err != nil || !found || s.Post == nil || s.Post.RoomID != m.Room {
		return m, false
	}
	if _, _, op, ok := sentledger.ParseRemotePersonKind(s.Kind); ok && op {
		m.Tier = rooms.TierOperator
	}
	return m, true
}

// readsAll reports whether this instance's agents may read m, a row of
// another instance in its local form that was not sent to them: a plain
// message of class current, where join.read_all is on for the owner of its
// room, or in a room of this instance's own for the sender's instance. It
// opens reading only: nothing here delivers, queues or wakes, and the row
// counts as nobody's order.
func (b *Broker) readsAll(m msgstore.Message) bool {
	if b.recRooms == nil || m.Kind != msgstore.KindMsg || m.Tier != "" {
		return false
	}
	inst, _, foreign := sentledger.ParseRemoteKind(m.From)
	if !foreign {
		if inst, _, _, foreign = sentledger.ParseRemotePersonKind(m.From); !foreign {
			return false
		}
	}
	return b.readAllIn(m.Room, inst)
}

// readAllIn is the join.read_all that holds in the room id for what
// instance inst wrote there.
func (b *Broker) readAllIn(id, inst string) bool {
	owner, ok := ids.RoomOwner(id)
	if !ok || b.recRooms == nil {
		return false
	}
	if owner != b.recRooms.cfg.Self {
		inst = owner
	}
	return b.recRooms.joins[inst].ReadAll
}

// foreignName is how an agent's read names a sender of another instance:
// its agent name or login (in the envelope's form, markerLogin), "@", and
// the local name this instance's config gives that instance (or its id's
// digits).
func (b *Broker) foreignName(from string) (kind, name string, ok bool) {
	if inst, agent, isAgent := sentledger.ParseRemoteKind(from); isAgent {
		return string(rooms.KindAgent), agent + "@" + b.instanceLabel(inst), true
	}
	if inst, login, _, isPerson := sentledger.ParseRemotePersonKind(from); isPerson {
		return string(rooms.KindUser), markerLogin(login) + "@" + b.instanceLabel(inst), true
	}
	return "", "", false
}

// instanceLabel is the local name of a pinned instance, or its id's
// digits.
func (b *Broker) instanceLabel(inst string) string {
	if b.recRooms != nil {
		return b.recRooms.pins.name(inst)
	}
	return instanceDigits(inst)
}

// TierPast is the Tier of a ChatMessage of another instance signed by a
// key that is no longer its instance's (class past).
const TierPast = tierPast

// viewForeign is a row of another instance (recordRooms.accept's local
// form) as the page shows it: the instance by the local name of its pin
// (or its id's digits), the person's login as text, operator only when
// this instance counts it so, and the unverified mark from the row's
// class. false for a row of this instance.
func (b *Broker) viewForeign(m msgstore.Message, v ChatMessage) (ChatMessage, bool) {
	v.Tier, v.Unverified = "", m.Tier == tierUnverified
	if m.Tier == tierPast {
		// Past: shown, never pushed or counted; the proxy
		// reads the word.
		v.Tier = TierPast
	}
	if inst, login, operator, person := sentledger.ParseRemotePersonKind(m.From); person {
		v.FromKind, v.Person, v.Instance = "remote", login, b.instanceLabel(inst)
		if operator {
			v.Tier = rooms.TierOperator
		}
	} else if inst, agent, remote := sentledger.ParseRemoteKind(m.From); remote {
		v.FromKind, v.From, v.Instance = "remote", agent, b.instanceLabel(inst)
	} else {
		return v, false
	}
	for _, t := range m.To {
		// An unverified row names no addressee: it reaches
		// none, and the page must not show it as said to one.
		if p, ok := parseLocal(t); ok && !v.Unverified {
			if n := b.partyName(p); n != "" {
				v.To = append(v.To, n)
			}
		}
	}
	if !v.Unverified {
		v.To = append(v.To, b.foreignTo(m)...)
	}
	if len(m.States) > 0 {
		v.States = b.viewStates(m)
	}
	return v, true
}
