package broker

// The reconcile and repair of the standing rooms' records (design 4.1,
// 4.3). Reconcile brings every own standing record in line with config:
// at start, after every change of the registry (spawn, destroy, seal), and
// at a spawn before it is answered. Repair puts on the chat server every
// local record it lacks or holds at a lower rev; a server record that is
// newer, or another at the same rev, is reported and left alone: only the
// operator's choice (lever identity records) signs above it. Failures are
// audited per room and fail closed for that room: a post there syncs it
// again first (recordRooms.ensure), and a spawn whose rooms failed is
// refused.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/rooms"
)

const (
	// recordRepairEvery is how often the loop compares the local records
	// with the server's (4.1: each minute).
	recordRepairEvery = time.Minute
	// recordWaitEvery is how often the loop looks for chat to answer
	// before the first repair.
	recordWaitEvery = 2 * time.Second
	// maxRoomListPages bounds the list pages one repair reads: 2048 local
	// records at 256 a page, with room to spare.
	maxRoomListPages = 16
)

// serverList is the server's triples of this instance's rooms, as serverRec
// by id; ok false when the list could not be read whole.
func (r *recordRooms) serverList(ctx context.Context) (map[string]serverRec, bool) {
	ctx, cancel := context.WithTimeout(ctx, recordCallTimeout)
	defer cancel()
	out := map[string]serverRec{}
	after := ""
	for range maxRoomListPages {
		page, more, err := r.srv.Rooms(ctx, r.cfg.Self, after)
		if err != nil {
			return nil, false
		}
		for _, t := range page {
			out[t.ID] = serverRec{Known: true, Rev: t.Rev, Digest: t.Hash}
		}
		if !more || len(page) == 0 {
			return out, true
		}
		after = page[len(page)-1].ID
	}
	return nil, false
}

// reconcile is one reconcile of the standing records, then a repair when
// the server answers. It returns the rooms that failed, each audited.
func (r *recordRooms) reconcile(ctx context.Context) []roomFailure {
	if r.set() == nil {
		return []roomFailure{{ID: "", Err: errors.New("no standing rooms")}}
	}
	list, listed := map[string]serverRec(nil), false
	if r.b.chatOn() == nil {
		list, listed = r.serverList(ctx)
	}
	failed, err := r.rs.reconcile(reconcileArgs{
		Write:      r.write(serverRec{}),
		IsOperator: func(l string) bool { return r.table.Tier(l) == rooms.TierOperator },
		HasRows:    func(id string) (bool, bool) { return r.hasRows(ctx, id) },
		Server: func(id string) serverRec {
			if !listed {
				return serverRec{}
			}
			if s, ok := list[id]; ok {
				return s
			}
			return serverRec{Known: true}
		},
		Audit: func(what, id string, dropped []string) {
			r.mu.Lock()
			r.epoch++
			delete(r.cache, id)
			r.unsent[id] = true
			r.mu.Unlock()
			r.audit(what, id, dropped)
		},
	})
	if err != nil {
		r.b.audit("rooms", "broker", "error", "chat records: reconcile: "+err.Error())
		return []roomFailure{{ID: "", Err: err}}
	}
	for _, f := range failed {
		r.fail(f.ID, f.Err)
	}
	if listed {
		failed = append(failed, r.repair(ctx, list)...)
	}
	return failed
}

// hasRows is whether the server holds a row of id: unknown when chat is
// down or the call fails, which reconcile takes as rows.
func (r *recordRooms) hasRows(ctx context.Context, id string) (bool, bool) {
	if r.b.chatOn() != nil {
		return false, false
	}
	ctx, cancel := context.WithTimeout(ctx, recordCallTimeout)
	defer cancel()
	msgs, _, err := r.b.chat.History(ctx, id, 0, 0, 1)
	if err != nil {
		return false, false
	}
	return len(msgs) > 0, true
}

// repair puts each local record the server lacks or holds at a lower rev,
// removes own tombstones past their keep, and reports a server record
// ahead of the local file (errServerAhead) without writing.
func (r *recordRooms) repair(ctx context.Context, list map[string]serverRec) []roomFailure {
	all, err := r.rs.records.ownIDs(r.cfg.Self)
	if err != nil {
		r.b.audit("rooms", "broker", "error", "chat records: repair: "+err.Error())
		return []roomFailure{{ID: "", Err: err}}
	}
	now := r.b.now()
	var failed []roomFailure
	fail := func(id string, err error) {
		r.fail(id, err)
		failed = append(failed, roomFailure{ID: id, Err: err})
	}
	for _, id := range all {
		r.forget(id)
		rec, err := r.record(id)
		if err != nil {
			fail(id, err)
			continue
		}
		if rec == nil {
			continue
		}
		if rec.Deleted && now.Sub(rec.Time) > ownTombstoneKeep {
			if err := r.rs.records.removeOwn(r.trust, id, now); err != nil {
				fail(id, err)
			}
			r.forget(id)
			continue
		}
		s := list[id]
		switch {
		case s.Rev > rec.Rev || s.Rev == rec.Rev && s.Digest != rec.DigestHex():
			fail(id, &serverAheadError{ID: id, Local: rec.Rev, Server: s.Rev})
			continue
		case s.Rev == rec.Rev:
			r.wrote(rec, true)
			r.ok(id)
			continue
		}
		if err := r.put(ctx, rec.Marshal()); err != nil {
			r.wrote(rec, false)
			fail(id, fmt.Errorf("%w: %w", errNotPut, err))
			continue
		}
		r.wrote(rec, true)
		r.ok(id)
	}
	return failed
}

// failuresFor is the failures that name a standing room p is a member of
// now, or the whole pass.
func (r *recordRooms) failuresFor(p rooms.Party, failed []roomFailure) []roomFailure {
	s := r.set()
	var out []roomFailure
	for _, f := range failed {
		if f.ID == "" || s == nil {
			out = append(out, f)
			continue
		}
		if sr, ok := s.Room(f.ID); ok {
			for _, m := range sr.Members {
				if lp, ok := r.localParty(m); ok && lp == p {
					out = append(out, f)
					break
				}
			}
		}
	}
	return out
}

// roomsAfterSpawn reconciles the records once agent is active and says
// why its rooms could not be brought in line, or nil: the spawn is then
// refused (fail closed), since a record still holding an earlier party of
// that name would let the new agent read what was said before it.
func (b *Broker) roomsAfterSpawn(ctx context.Context, agent string) error {
	r := b.recRooms
	if r == nil {
		return nil
	}
	bad := r.failuresFor(rooms.Agent(agent), r.reconcile(ctx))
	// A record the server is ahead of, or that is not on the server yet,
	// does not make the spawn unsafe: the local file is the truth and holds
	// the new agent's span. Only a room whose record could not be written
	// here is.
	var why []string
	for _, f := range bad {
		var ahead *serverAheadError
		if errors.As(f.Err, &ahead) || errors.Is(f.Err, errNotPut) {
			continue
		}
		why = append(why, f.ID+": "+f.Err.Error())
	}
	if len(why) > 0 {
		return fmt.Errorf("the records of its rooms could not be brought in line: %s", strings.Join(why, "; "))
	}
	return nil
}

// runRecords is the records loop: one reconcile at start, another after
// every change of the registry, a repair each recordRepairEvery, and, while
// chat has not answered since the start or since it was last down, a look
// each recordWaitEvery, so the first repair follows chat's start closely.
// It ends at recStop or the end of the broker's background work.
func (b *Broker) runRecords() {
	defer b.recJob.Done()
	r := b.recRooms
	r.reconcile(b.background())
	repaired := b.chatOn() == nil
	for {
		ctx := b.background()
		every := cmpDuration(b.recordEvery, recordRepairEvery)
		if !repaired {
			every = min(every, recordWaitEvery)
		}
		t := time.NewTimer(every)
		select {
		case <-b.recStop:
			t.Stop()
			return
		case <-ctx.Done():
			t.Stop()
			return
		case <-b.workers.changed:
			t.Stop()
			r.reconcile(ctx)
			repaired = repaired && b.chatOn() == nil
		case <-t.C:
			switch {
			case b.chatOn() != nil:
				repaired = false
			case !repaired:
				r.reconcile(ctx)
				repaired = true
			default:
				if list, ok := r.serverList(ctx); ok {
					r.repair(ctx, list)
				}
			}
		}
	}
}
