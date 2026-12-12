package broker

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/rooms"
)

// The byte and count budgets of web chat. Agents and web users are
// hostile: a contact must not be able to fill an agent's delivery queue so
// the operator's posts fail, rotate its own sent-ledger file so its queued
// posts stop verifying, or push a room's history out of the store; and an
// agent must not rotate away a room's history with chat_send.
//
// Bytes are counted as JSON carries the text (jsonSize), since that is what
// the store and the sent ledger write.
const (
	// webOperatorPosts... and webContactPosts... bound one login's web
	// posts, to all its agents together, over the last hour, by its tier. A contact's
	// budget keeps its posts far inside its sent-ledger file
	// (sentledger.RotateCap, 1 MiB per agent and login) and its room.
	webOperatorPostsPerHour     = 240
	webOperatorPostBytesPerHour = 2 << 20
	webContactPostsPerHour      = 30
	webContactPostBytesPerHour  = 256 << 10

	// The shares of one agent's delivery queue (webQueueCap): one login
	// holds at most its tier's share, and contacts together at most
	// webQueueContactsShare, so contacts can never take the slots an
	// operator's post needs.
	webQueueOperatorShare = 32
	webQueueContactShare  = 8
	webQueueContactsShare = 32

	// chat_send's text budget per agent and room over the last hour. A
	// room keeps its newest 4 to 8 MiB (msgstore), so an agent at its
	// budget needs many hours to rotate a room's history away.
	chatSendOperatorBytesPerHour = 512 << 10
	chatSendContactBytesPerHour  = 128 << 10
)

// jsonSize is text's size as JSON carries it.
func jsonSize(text string) int {
	b, _ := json.Marshal(text)
	return len(b)
}

// hourBudget counts each key's uses and bytes over the last hour, in
// memory. A restart forgets it.
type hourBudget struct {
	mu   sync.Mutex
	uses map[string][]budgetUse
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
	for i < len(list) && now.Sub(list[i].t) >= time.Hour {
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

// webPostLimits are a tier's post count and bytes per hour.
func webPostLimits(tier string) (uses, bytes int) {
	if tier == rooms.TierOperator {
		return webOperatorPostsPerHour, webOperatorPostBytesPerHour
	}
	return webContactPostsPerHour, webContactPostBytesPerHour
}

// chatSendBytes is chat_send's hourly text budget for a room with a person
// of tier.
func chatSendBytes(tier string) int {
	if tier == rooms.TierOperator {
		return chatSendOperatorBytesPerHour
	}
	return chatSendContactBytesPerHour
}
