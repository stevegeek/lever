package broker

// Clear history: an operator removes every message of a room this instance
// owns. The room's record gets a raised cut (a signed time), so no reader
// is shown a row from before it, whatever the chat server holds; the server
// deletes those rows when it takes the record.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/rooms"
)

// RoomClearRequest is the body of POST PathOperatorRoomsClear.
type RoomClearRequest struct {
	Login string `json:"login"`
	Room  string `json:"room"`
}

// RoomClearResponse answers it. Pending: the clear stands on this instance
// and the chat server has not taken it yet; it heals.
type RoomClearResponse struct {
	Pending bool `json:"pending,omitempty"`
}

// clearedWhy is why a message that waited for a room's agent is dropped.
const clearedWhy = "the room's history was cleared before it was delivered"

// mayClear reports whether the operator login may clear the room key: one
// this instance owns, with a live record (one without has no message). A
// room of two is its own person's to clear, no other operator's.
func (b *Broker) mayClear(login, key string) bool {
	if b.recRooms == nil || b.roomq().Tier(login) != rooms.TierOperator || !isStandingKey(key) && !isPageKey(key) {
		return false
	}
	if k := keyKind(key); (k == "dm" || k == "remote") && !b.roomq().May(rooms.User(login), rooms.Post, key) {
		return false
	}
	rec, err := b.recRooms.record(b.roomID(key))
	return err == nil && rec != nil && !rec.Deleted
}

func (b *Broker) handleOperatorRoomsClear(w http.ResponseWriter, r *http.Request) {
	var req RoomClearRequest
	if err := decodeStrict(w, r, smallBodyLimit, &req); err != nil {
		b.writeRoomRefusal(w, req.Login, "clear", roomRefusal(http.StatusBadRequest, ReasonBadRequest, "bad request"))
		return
	}
	if rf := b.roomOperator(req.Login); rf != nil {
		b.writeRoomRefusal(w, req.Login, "clear", rf)
		return
	}
	if err := b.chatOn(); err != nil {
		b.writeRoomRefusal(w, req.Login, "clear", roomRefusal(http.StatusServiceUnavailable, ReasonRoomUnavailable, "chat is off"))
		return
	}
	key, ok := b.chatRoomFor(req.Login, req.Room)
	if !ok || !b.mayClear(req.Login, key) {
		b.writeRoomRefusal(w, req.Login, "clear", refusedNoRoomOnPage)
		return
	}
	pending, rf := b.clearRoom(r.Context(), key, req.Login)
	if rf != nil {
		b.writeRoomRefusal(w, req.Login, "clear", rf)
		return
	}
	writeJSONStatus(w, pageStatus(http.StatusOK, pending), RoomClearResponse{Pending: pending})
}

// clearRoom clears the room key for login. It holds the room's post lock,
// so a post under way is stored and queued before the cut and goes with the
// rest, and the next one comes after it.
func (b *Broker) clearRoom(ctx context.Context, key, login string) (pending bool, rf *refusal) {
	l := b.lockFor("room\x00" + key)
	l.Lock()
	defer l.Unlock()
	var slot rateSlot
	defer slot.release()
	id := b.roomID(key)
	stands := false
	done := func() {
		stands = true
		slot.keep()
	}
	if isPageKey(key) {
		_, pending, rf = b.recRooms.writePage(ctx, id, pageWrite{}, func(prev *identity.Record) (pageWant, *refusal) {
			if rf := slot.take(b, login); rf != nil {
				return pageWant{}, rf
			}
			next := b.recRooms.wantOf(prev)
			next.clear = true
			return next, nil
		}, done)
	} else if rf = slot.take(b, login); rf == nil {
		pending, rf = b.recRooms.clearStanding(ctx, id, done)
	}
	if !stands {
		return false, rf
	}
	// The cut stands here, whatever the chat server said of it.
	b.dropCleared(key)
	b.audit("rooms", chatActor(login), "allow", "cleared the history of a "+keyKind(key)+" room", "room", id, "pending", pending)
	if _, shared := b.multiRoom(key); shared {
		// It takes no system line: the page is told to read the room again.
		b.publishChat(ChatEvent{Kind: "message", Room: id, FromKind: partySystem})
	} else {
		b.roomSystem(ctx, key, b.partyWords(rooms.User(login), false)+" cleared the history")
	}
	return pending, rf
}

// dropCleared drops what still waits in the queues of the room's agents
// from before its cut (queuedStillAllowed), and tells the agents that sent it.
func (b *Broker) dropCleared(key string) {
	if b.queue == nil {
		return
	}
	members, _ := b.roomq().Members(key)
	for _, m := range members {
		if m.Kind != rooms.KindAgent || b.queue.count(m.Name) == 0 {
			continue
		}
		unlock := b.queue.lock(m.Name)
		b.sweepLocked(m.Name)
		unlock()
	}
}

// clearedSince reports whether the history of the room id was cleared after
// a message signed at at was posted: a delivery that still waits is dropped.
// Both are the room's own times (the server refuses a post from before the
// cut), so it holds for a room of another owner too.
func (r *recordRooms) clearedSince(id string, at time.Time) bool {
	if r == nil || at.IsZero() || !r.onRecords(id) {
		return false
	}
	rec, err := r.record(id)
	return err == nil && rec != nil && rec.Cut.After(at)
}

// clearStanding raises the cut of the standing room id to now, writes the
// record here and puts it on the server. done runs when the cut stands here.
func (r *recordRooms) clearStanding(ctx context.Context, id string, done func()) (pending bool, rf *refusal) {
	unavailable := func(err error) *refusal {
		r.b.audit("rooms", "broker", "error", "clear "+id+": "+err.Error())
		return roomRefusal(http.StatusServiceUnavailable, ReasonRoomUnavailable, "the room's record cannot be written now; nothing changed")
	}
	ahead := roomRefusal(http.StatusConflict, ReasonRoomServerAhead,
		"the chat server holds a newer record of this room than this instance; nothing changed: run lever identity records")
	if r.aheadFailure(id) != nil {
		return false, ahead
	}
	srv := r.serverOf(id)
	if !srv.Known {
		if srv = r.serverRecOf(ctx, id); !srv.Known {
			return false, unavailable(fmt.Errorf("%w: %s", errServerUnknown, id))
		}
		r.serverHas(id, srv, true)
	}
	rec, err := r.rs.clearRecord(r.write(srv), id, r.wrote)
	if err != nil {
		r.forget(id)
		if errors.Is(err, errServerAhead) {
			r.fail(id, err)
			return false, ahead
		}
		return false, unavailable(err)
	}
	r.audit("clear", id, nil)
	return r.putChange(ctx, rec, false, done)
}

// clearRecord signs the live standing record of id again with its cut at
// now. keep is given the record before the set's lock is let go
// (syncRecord).
func (rs *roomSet) clearRecord(w ownWrite, id string, keep func(*identity.Record)) (*identity.Record, error) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	prev, err := rs.records.ownRecord(w.Trust, id)
	if err != nil {
		return nil, err
	}
	if prev == nil || prev.Deleted {
		return nil, fmt.Errorf("chat records: %s has no live record", id)
	}
	next := cloneRecord(prev)
	raiseCut(&next, clearCut(prev, w.Now))
	rec, _, err := rs.records.signOwn(w, next)
	if err != nil {
		return nil, err
	}
	keep(rec)
	return rec, nil
}

// clearCut is the cut of a clear at now: never before prev's time, which is
// the time signOwn signs at when the clock went back.
func clearCut(prev *identity.Record, now time.Time) time.Time {
	if now = signedNow(now); now.Before(prev.Time) {
		return prev.Time
	}
	return now
}
