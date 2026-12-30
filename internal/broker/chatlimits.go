package broker

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
)

// The hourly budgets of every party message (plan 3.6), kept in the broker
// and forgotten at a restart. Agents and web users are hostile: no sender
// may fill an agent's queue against the operator, rotate a room's history
// away with volume, or loop with another agent for ever.
//
// Bytes are counted as JSON carries the text (jsonSize).
const (
	// A person's posts, to all rooms together. A contact's post counts
	// once for each agent it is delivered to.
	webOperatorPostsPerHour     = 240
	webOperatorPostBytesPerHour = 2 << 20
	webContactPostsPerHour      = 30
	webContactPostBytesPerHour  = 256 << 10

	// An agent's posts: addressed ones (or ones that reach no agent), posts
	// to a whole room (for each room), the deliveries it causes, and posts
	// in rooms that hold a contact (all such rooms together).
	agentAddressedPerHour   = 120
	agentWholeRoomPerHour   = 20
	agentDeliveriesPerHour  = 600
	agentContactRoomPerHour = 30

	// An agent's text in one room. A room keeps its newest 4 to 8 MiB, so an
	// agent at its budget needs many hours to rotate a room's history away.
	agentRoomBytesPerHour        = 512 << 10
	agentContactRoomBytesPerHour = 128 << 10
)

// jsonSize is text's size as JSON carries it.
func jsonSize(text string) int {
	b, _ := json.Marshal(text)
	return len(b)
}

// hourBudget counts each key's uses and bytes over the last hour, in
// memory. A restart forgets it.
type hourBudget struct {
	mu     sync.Mutex
	uses   map[string][]budgetUse
	window time.Duration // an hour when 0
}

type budgetUse struct {
	t time.Time
	n int
}

// take counts one use of n bytes by key at now, and reports true, when it
// keeps key within maxUses uses and maxBytes bytes in the last hour
// (maxUses 0: no count limit; maxBytes 0: no byte limit). Otherwise it
// counts nothing.
func (h *hourBudget) take(key string, now time.Time, n, maxUses, maxBytes int) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	list := h.pruneLocked(key, now)
	total := n
	for _, u := range list {
		total += u.n
	}
	if !withinBudget(len(list)+1, total, maxUses, maxBytes) {
		return false
	}
	if h.uses == nil {
		h.uses = map[string][]budgetUse{}
	}
	h.uses[key] = append(list, budgetUse{t: now, n: n})
	return true
}

// give takes back one use of no bytes that take counted for key at at (a
// change that did not stand).
func (h *hourBudget) give(key string, at time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	list := h.uses[key]
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].n == 0 && list[i].t.Equal(at) {
			h.uses[key] = slices.Delete(list, i, i+1)
			return
		}
	}
}

// fits is take without counting.
func (h *hourBudget) fits(key string, now time.Time, n, maxUses, maxBytes int) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	list := h.pruneLocked(key, now)
	total := n
	for _, u := range list {
		total += u.n
	}
	return withinBudget(len(list)+1, total, maxUses, maxBytes)
}

// withinBudget is whether uses and bytes keep to the limits (0: none).
func withinBudget(uses, bytes, maxUses, maxBytes int) bool {
	return (maxUses == 0 || uses <= maxUses) && (maxBytes == 0 || bytes <= maxBytes)
}

func (h *hourBudget) pruneLocked(key string, now time.Time) []budgetUse {
	list := h.uses[key]
	i := 0
	for i < len(list) && now.Sub(list[i].t) >= cmpDuration(h.window, time.Hour) {
		i++
	}
	if i == len(list) {
		delete(h.uses, key)
		return nil
	}
	list = list[i:]
	h.uses[key] = list
	return list
}

// budgetTake is one count a post takes from one budget once it is stored.
type budgetTake struct {
	h                *hourBudget
	key              string
	uses, n          int // uses entries of n bytes each
	maxUses, maxByte int
}

func (t budgetTake) fits(now time.Time) bool {
	t.h.mu.Lock()
	defer t.h.mu.Unlock()
	list := t.h.pruneLocked(t.key, now)
	total := t.n * t.uses
	for _, u := range list {
		total += u.n
	}
	return withinBudget(len(list)+t.uses, total, t.maxUses, t.maxByte)
}

// take counts it at now; the caller checked fits under the sender's lock.
func (t budgetTake) take(now time.Time) {
	for range t.uses {
		t.h.mu.Lock()
		if t.h.uses == nil {
			t.h.uses = map[string][]budgetUse{}
		}
		t.h.uses[t.key] = append(t.h.pruneLocked(t.key, now), budgetUse{t: now, n: t.n})
		t.h.mu.Unlock()
	}
}

// postBudget checks a post against every budget it counts for and returns
// the counts to take once it is stored, or the refusal. a is the post's
// addressing; size its text's size. A contact's post counts once for each
// agent it is addressed to for delivery, skipped ones included: the skip is
// decided later, and the stricter count is the simpler one.
func (b *Broker) postBudget(sender rooms.Party, tier, room string, a rooms.Addressing, contacts bool, size int, now time.Time) ([]budgetTake, *refusal) {
	var takes []budgetTake
	if sender.Kind == rooms.KindUser {
		t := budgetTake{h: &b.webPosts, key: sender.String(), uses: 1, n: size,
			maxUses: webOperatorPostsPerHour, maxByte: webOperatorPostBytesPerHour}
		if tier != rooms.TierOperator {
			t.uses, t.maxUses, t.maxByte = max(len(a.Deliver), 1), webContactPostsPerHour, webContactPostBytesPerHour
		}
		if !t.fits(now) {
			return nil, refuseChat(http.StatusTooManyRequests, ReasonChatRate, "too many posts this hour")
		}
		return []budgetTake{t}, nil
	}
	slug := sender.Name
	if len(a.To) > 0 || len(a.Deliver) == 0 {
		takes = append(takes, budgetTake{h: &b.sendHour, key: "addressed\x00" + slug, uses: 1, maxUses: agentAddressedPerHour})
	} else {
		takes = append(takes, budgetTake{h: &b.sendHour, key: "whole\x00" + slug + "\x00" + room, uses: 1, maxUses: agentWholeRoomPerHour})
	}
	if n := len(a.Deliver); n > 0 {
		takes = append(takes, budgetTake{h: &b.sendHour, key: "deliveries\x00" + slug, uses: n, maxUses: agentDeliveriesPerHour})
	}
	roomBytes := agentRoomBytesPerHour
	if contacts {
		roomBytes = agentContactRoomBytesPerHour
		takes = append(takes, budgetTake{h: &b.sendHour, key: "contact-rooms\x00" + slug, uses: 1, maxUses: agentContactRoomPerHour})
	}
	takes = append(takes, budgetTake{h: &b.sendBytes, key: room + "\x00" + slug, uses: 1, n: size, maxByte: roomBytes})
	for _, t := range takes {
		if !t.fits(now) {
			return nil, refuseChat(http.StatusTooManyRequests, ReasonChatRate, "too many messages, or too much text, this hour; send less, or wait")
		}
	}
	return takes, nil
}

// contactRule applies stage 1's answer and start rules
// (remote.agent_messages) to an agent's post in a room that holds a
// contact, counted for that room (plan 3.6): nil when it may post.
func (b *Broker) contactRule(ctx context.Context, slug, room string) *refusal {
	th, err := b.contactThread(ctx, room, slug, nil)
	if err != nil {
		return refusedNoStore
	}
	now := b.now()
	if word, next := b.contactAllowed(slug, th, now); word != "" {
		r := refuseChat(http.StatusTooManyRequests, word, contactLimitNote(b, th, next, now))
		r.next = next
		return r
	}
	return nil
}

// contactThread is a room that holds a contact as the rules see it for one
// agent: the newest post, by signed time, of any contact (of peer, when
// peer is set), and the times of the agent's own posts after it (all of
// them when no such post exists), each counted once by id, from the room's newest page of verified messages only, read as
// the agent. A contact's post is a person's post signed with the contact
// tier. The server's counts decide nothing.
type contactThread struct {
	lastOwn *time.Time
	since   []time.Time
}

// A server can hide messages, and hiding the agent's own posts would loosen
// the rules. So the agent's posts this broker stored in the room (ownPosts)
// count too when the page lacks them: what a server hides can only make
// the rules stricter, within this broker's life. A genuine post that aged
// off the newest page counts too: stricter still, never looser. A restart
// forgets them; the hourly budget of posts in rooms that hold a contact
// still holds.
func (b *Broker) contactThread(ctx context.Context, room, slug string, peer *rooms.Party) (contactThread, error) {
	agent := rooms.Agent(slug)
	msgs, _, err := b.readRoom(ctx, agent, room, 0, 0)
	if err != nil {
		return contactThread{}, err
	}
	// Decide by each message's signed time, never by the server's order:
	// a server can move or replay posts, but not re-sign them.
	var th contactThread
	for _, m := range msgs {
		if m.Imported || m.Kind != msgstore.KindMsg {
			continue
		}
		if peer != nil && m.From == peer.String() ||
			peer == nil && m.Tier == rooms.TierContact && strings.HasPrefix(m.From, string(rooms.KindUser)+":") {
			if th.lastOwn == nil || m.Time.After(*th.lastOwn) {
				t := m.Time
				th.lastOwn = &t
			}
		}
	}
	after := func(t time.Time) bool { return th.lastOwn == nil || t.After(*th.lastOwn) }
	seen := make(map[string]bool, len(msgs))
	for _, m := range msgs {
		if m.Imported || m.Kind != msgstore.KindMsg || m.From != agent.String() || seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		if after(m.Time) {
			th.since = append(th.since, m.Time)
		}
	}
	for _, p := range b.ownPosts.of(room, slug, b.now()) {
		if !seen[p.id] && after(p.at) {
			seen[p.id] = true
			th.since = append(th.since, p.at)
		}
	}
	slices.SortFunc(th.since, func(a, c time.Time) int { return a.Compare(c) })
	return th, nil
}

// ownPosts keeps, for each agent and room that holds a contact, the ids and
// times of the agent's newest posts this broker stored there: at most
// ownPostsKeep of them, none older than ownPostsTTL.
type ownPosts struct {
	mu sync.Mutex
	m  map[string][]ownPost
}

type ownPost struct {
	id string
	at time.Time
}

const (
	ownPostsKeep = 64
	ownPostsTTL  = 30 * 24 * time.Hour
)

func ownPostsKey(room, slug string) string { return room + "\x00" + slug }

// add records one stored post.
func (o *ownPosts) add(room, slug, id string, at time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.m == nil {
		o.m = map[string][]ownPost{}
	}
	k := ownPostsKey(room, slug)
	list := append(o.m[k], ownPost{id: id, at: at})
	if len(list) > ownPostsKeep {
		list = slices.Clone(list[len(list)-ownPostsKeep:])
	}
	o.m[k] = list
}

// of is the agent's recorded posts in room, newer than ownPostsTTL.
func (o *ownPosts) of(room, slug string, now time.Time) []ownPost {
	o.mu.Lock()
	defer o.mu.Unlock()
	k := ownPostsKey(room, slug)
	var out []ownPost
	for _, p := range o.m[k] {
		if now.Sub(p.at) < ownPostsTTL {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		delete(o.m, k)
	} else {
		o.m[k] = out
	}
	return slices.Clone(out)
}

// contactStarted is the agent's messages after the contact's last post
// that count as messages it started: those after the reply window, or all
// of them when the contact never wrote.
func contactStarted(th contactThread) []time.Time {
	if th.lastOwn == nil {
		return th.since
	}
	end := th.lastOwn.Add(contactReplyWindow)
	var out []time.Time
	for _, t := range th.since {
		if !t.Before(end) {
			out = append(out, t)
		}
	}
	return out
}

// contactAllowed applies stage 1's answer and start rules to an agent's
// next message to a contact in their room of two. next is when a limit
// lifts by time alone; zero when it does not.
func (b *Broker) contactAllowed(slug string, th contactThread, now time.Time) (word string, next time.Time) {
	var last time.Time
	if th.lastOwn != nil {
		last = *th.lastOwn
		if now.Sub(last) < contactReplyWindow {
			if len(th.since) < contactRepliesPerPost {
				return "", time.Time{}
			}
			return refuseLimit, time.Time{}
		}
	}
	if !b.agentMsgs.Enabled {
		return refuseLimit, time.Time{}
	}
	if ok, next := initiateDecision(contactStarted(th), last, b.agentMsgs.FollowUpAfter, b.agentMsgs.maxOpen(slug), now); !ok {
		return refuseLimit, next
	}
	return "", time.Time{}
}

func contactLimitNote(b *Broker, th contactThread, next, now time.Time) string {
	switch {
	case !next.IsZero():
		return "your last message to this contact is unanswered; wait for next_allowed_at or their answer"
	case th.lastOwn == nil || now.Sub(*th.lastOwn) >= contactReplyWindow:
		if b.agentMsgs.Enabled {
			return "you have reached your limit of unanswered messages to this contact (max_open); wait for their answer"
		}
		return "you may answer a contact only within 24 hours of their post; wait for them to write"
	}
	return "you have used the answers this contact's last post allows; wait for them to write"
}
