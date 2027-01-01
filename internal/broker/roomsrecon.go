package broker

// The reconcile and repair of the standing rooms' records. Reconcile brings every own standing record in line with config:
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
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/rooms"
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

// reconcile is one full pass: a reconcile of the standing records, then a
// repair when the server answers. It returns the rooms that failed, each
// audited and kept for FailedRooms.
func (r *recordRooms) reconcile(ctx context.Context) []roomFailure {
	return r.reconcilePass(ctx, true)
}

// reconcilePass is one reconcile of the standing records and, with repair,
// the repair after it. Nothing waits on the network while the set's lock
// is held: the server's list and its "has rows" answers are read first. A
// room whose server record is not known (chat down, or the list did not
// read) is not written: it is a failure (errServerUnknown), tried again by
// the records loop, so nothing is signed above a server that is ahead.
func (r *recordRooms) reconcilePass(ctx context.Context, repair bool) []roomFailure {
	failed, _ := r.reconcileListed(ctx, repair)
	return failed
}

// reconcileListed is reconcilePass, and whether the server's list was read
// whole: without it no room was compared with the server.
func (r *recordRooms) reconcileListed(ctx context.Context, repair bool) (failed []roomFailure, listed bool) {
	if r.set() == nil {
		err := errors.New("no standing rooms")
		r.fail("", err)
		// A hub: the list is for the repair alone, which reads its own.
		return []roomFailure{{ID: "", Err: err}}, r.b.chatOn() == nil
	}
	var list map[string]serverRec
	if r.b.chatOn() == nil {
		list, listed = r.serverList(ctx)
	}
	if listed {
		r.signedFirsts(ctx, list)
		r.syncedFromList(list)
	}
	rows := r.retiringRows(ctx)
	failed, err := r.rs.reconcile(reconcileArgs{
		Write:      r.write(serverRec{}),
		IsOperator: func(l string) bool { return r.policy.Tier(l) == rooms.TierOperator },
		HasRows: func(id string) (bool, bool) {
			has, ok := rows[id]
			return has, ok
		},
		Server: func(id string) serverRec {
			if listed {
				if s, ok := list[id]; ok {
					return s
				}
				return serverRec{Known: true}
			}
			return r.serverOf(id)
		},
		NeedServer: true,
		Audit: func(what, id string, dropped []string) {
			r.forget(id)
			r.audit(what, id, dropped)
		},
		Bounded: func(now map[string]string) { r.setBounded(now, true) },
	})
	if err != nil {
		r.fail("", err)
		return []roomFailure{{ID: "", Err: err}}, listed
	}
	r.ok("")
	r.rescan()
	// The rooms made on the page drop the members that may no longer be
	// members (roomspage.go), against the same server state.
	failed = append(failed, r.prunePages(func(id string) serverRec {
		if listed {
			if s, ok := list[id]; ok {
				return s
			}
			return serverRec{Known: true}
		}
		return r.serverOf(id)
	})...)
	for _, f := range failed {
		r.fail(f.ID, f.Err)
	}
	if listed && repair {
		failed = append(failed, r.repair(ctx, list)...)
	}
	return failed, listed
}

// signedFirsts replaces, in list, the triple of each standing id config
// wants that has no local file and a rev on the server with the server's
// record as serverRecOf reads it, so a first record there is signed above
// a rev this instance signed and never above a number from the list alone
// (errServerUnsigned). At most maxOrphanChecks are fetched a pass.
func (r *recordRooms) signedFirsts(ctx context.Context, list map[string]serverRec) {
	set := r.set()
	if set == nil {
		return
	}
	local, err := r.rs.records.ownIDs(r.cfg.Self)
	if err != nil {
		return
	}
	checks := 0
	for _, id := range slices.Sorted(maps.Keys(list)) {
		if list[id].Rev == 0 || checks >= maxOrphanChecks {
			continue
		}
		if _, wanted := set.Room(id); !wanted {
			continue
		}
		if _, found := slices.BinarySearch(local, id); found {
			continue
		}
		checks++
		if s := r.serverRecOf(ctx, id); s.Known {
			list[id] = s
		}
	}
}

// retiringRows asks the server, before the reconcile takes the set's lock,
// whether each live standing record config no longer wants has rows: the
// one fact a retire needs from it. A room missing from the answer counts
// as having rows (it is retired, not made a tombstone). The set may change
// between this and the reconcile; a room that starts to retire meanwhile
// is then retired, which is the safe side.
func (r *recordRooms) retiringRows(ctx context.Context) map[string]bool {
	out := map[string]bool{}
	s := r.set()
	if s == nil || r.b.chatOn() != nil {
		return out
	}
	all, err := r.rs.records.ownIDs(r.cfg.Self)
	if err != nil {
		return out
	}
	for _, id := range all {
		if _, wanted := s.Room(id); wanted {
			continue
		}
		rec, err := r.record(id)
		if err != nil || rec == nil || rec.Deleted || !standingRecordOf(rec) {
			continue
		}
		if has, known := r.hasRows(ctx, id); known {
			out[id] = has
		}
	}
	return out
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

// repair puts each local record the server lacks or holds at a lower rev
// (syncOwn: signed again first when the server would refuse it for its
// age), removes own tombstones past their keep once the server lists no
// record of the id (the records loop then reconciles: a remote/ room may
// have waited for the space), reports a server record ahead of the local file
// (errServerAhead) without writing, and reports each room the server
// holds with no local file (orphans).
func (r *recordRooms) repair(ctx context.Context, list map[string]serverRec) []roomFailure {
	all, err := r.rs.records.ownIDs(r.cfg.Self)
	if err != nil {
		r.fail("", err)
		return []roomFailure{{ID: "", Err: err}}
	}
	now := r.b.now()
	var failed []roomFailure
	fail := func(id string, err error) {
		r.fail(id, err)
		failed = append(failed, roomFailure{ID: id, Err: err})
	}
	var local []string
	for _, id := range all {
		r.forget(id)
		rec, err := r.record(id)
		if err != nil {
			fail(id, err)
			local = append(local, id)
			continue
		}
		if rec == nil {
			continue
		}
		s, listed := list[id]
		if !listed {
			s = serverRec{Known: true} // the list is whole: the server holds none
		}
		if rec.Deleted && now.Sub(rec.Time) > ownTombstoneKeep && !listed {
			// The server holds no record of it (its own tombstone expired
			// too): nothing is left to bring in line.
			if err := r.rs.records.removeOwn(r.trustNow(), id, now); err != nil {
				fail(id, err)
				local = append(local, id)
			} else {
				r.mu.Lock()
				delete(r.tombs, id)
				r.mu.Unlock()
				select {
				case r.wake <- struct{}{}:
				default:
				}
			}
			r.forget(id)
			r.serverUnknown(id)
			continue
		}
		local = append(local, id)
		if err := aheadOf(s, rec); err != nil {
			fail(id, err)
			continue
		}
		if s.Rev == rec.Rev {
			r.ok(id)
			continue
		}
		if _, err := r.syncOwn(ctx, id, s); err != nil {
			failed = append(failed, roomFailure{ID: id, Err: err})
		}
	}
	failed = append(failed, r.resign(ctx, list)...)
	// A failure of an id with no local file (a post whose first record
	// could not be written) is not kept past a repair: the next post there
	// tries again, and the record loop has nothing to retry. Orphans are
	// found again below.
	r.mu.Lock()
	for id := range r.failed {
		if _, found := slices.BinarySearch(local, id); id != "" && !found {
			delete(r.failed, id)
		}
	}
	r.mu.Unlock()
	return append(failed, r.orphans(ctx, list, local)...)
}

// failuresFor is the failures that name a standing room p is a member of
// now, or the whole pass. A remote/ room with no live record here is left
// out: it has no row and no earlier party of p's name, and the records loop
// writes it later, so another instance's pin or a chat server that is down
// stops no spawn.
func (r *recordRooms) failuresFor(p rooms.Party, failed []roomFailure) []roomFailure {
	s := r.set()
	var out []roomFailure
	for _, f := range failed {
		if f.ID == "" || s == nil {
			out = append(out, f)
			continue
		}
		if sr, ok := s.Room(f.ID); ok {
			if strings.HasPrefix(sr.Slot, ids.SlotRemote) {
				if rec, err := r.record(f.ID); err == nil && (rec == nil || rec.Deleted) {
					continue
				}
			}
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

// spawnRecordsWait bounds the records work inside a spawn request: one
// list and the "has rows" questions of a reconcile, no repair.
const spawnRecordsWait = 20 * time.Second

// roomsAfterSpawn reconciles the records once agent is active and says
// why its rooms could not be brought in line, or nil: the spawn is then
// refused (fail closed), since a record still holding an earlier party of
// that name would let the new agent read what was said before it. It is a
// reconcile only (the records loop repairs after it, woken by the same
// registry change), bounded by spawnRecordsWait. A room the reconcile could
// not write, for whatever reason (its file, a server ahead, a server not
// known), does not hold the new agent's span; only a remote/ room with no
// live record yet is exempt (failuresFor).
func (b *Broker) roomsAfterSpawn(ctx context.Context, agent string) error {
	r := b.recRooms
	if r == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, spawnRecordsWait)
	defer cancel()
	bad := r.failuresFor(rooms.Agent(agent), r.reconcilePass(ctx, false))
	if len(bad) == 0 {
		return nil
	}
	why := make([]string, 0, len(bad))
	for _, f := range bad {
		why = append(why, f.ID+": "+f.Err.Error())
	}
	return fmt.Errorf("the records of its rooms could not be brought in line: %s", strings.Join(why, "; "))
}

const (
	// recordRetryFirst and recordRetryMost bound the wait before the
	// records loop tries failed rooms again: it doubles from the first to
	// the most while a pass still fails.
	recordRetryFirst = time.Minute
	recordRetryMost  = 30 * time.Minute
)

// runRecords is the records loop: one reconcile at start, a reconcile of
// the local records only after every change of the registry (the next
// repair puts them), a repair each recordRepairEvery, and, while
// no pass has read the server's list since the start or since chat was last
// down, a look after recordWaitEvery, so the first repair follows chat's
// start closely. That wait doubles up to recordRepairEvery while chat
// answers and its list does not read; such a pass compared nothing, so it
// does not count for the wait below.
// While the last reconcile had failures, the timer runs a full reconcile
// in place of the repair once recordRetryFirst has passed, doubling the
// wait up to recordRetryMost while one still fails (a retiring room
// whose write failed heals without another registry change). It ends at
// recStop or the end of the broker's background work.
func (b *Broker) runRecords() {
	defer b.recJob.Done()
	r := b.recRooms
	first := cmpDuration(b.recordRetry, recordRetryFirst)
	failed, repaired := r.reconcileListed(backgroundPuts(b.background()), true)
	repaired = repaired && b.chatOn() == nil // chat may have gone down in the pass
	pending, backoff := len(failed) > 0, first
	retryAt := b.now().Add(backoff)
	wait := recordWaitEvery
	reconcile := func(ctx context.Context) {
		failed, repaired = r.reconcileListed(ctx, true)
		repaired = repaired && b.chatOn() == nil
		pending = len(failed) > 0
		switch {
		case !repaired:
			wait = min(2*wait, recordRepairEvery)
		case pending:
			backoff = min(2*backoff, recordRetryMost)
		default:
			backoff = first
		}
		retryAt = b.now().Add(backoff)
	}
	// tick is when the timer fires next: a registry change does not move
	// it, so the repair keeps its pace under spawn churn.
	var tick time.Time
	for {
		ctx := backgroundPuts(b.background())
		if tick.IsZero() {
			every := cmpDuration(b.recordEvery, recordRepairEvery)
			if !repaired {
				every = min(every, wait)
			}
			tick = time.Now().Add(every)
		}
		t := time.NewTimer(max(0, time.Until(tick)))
		select {
		case <-b.recStop:
			t.Stop()
			return
		case <-ctx.Done():
			t.Stop()
			return
		case <-b.workers.changed:
			t.Stop()
			// The local records only: the repair of the next tick puts
			// what changed, so spawn churn costs at most one put a room
			// each recordRepairEvery. A post there puts its
			// room first (ensure).
			if len(r.reconcilePass(ctx, false)) > 0 && !pending {
				pending, retryAt = true, b.now().Add(backoff)
			}
		case <-r.wake:
			t.Stop()
			reconcile(ctx)
			if !repaired {
				tick = time.Time{}
			}
		case <-t.C:
			tick = time.Time{}
			switch {
			case b.chatOn() != nil:
				repaired, wait = false, recordWaitEvery
			case !repaired:
				// The list alone until it reads: a pass without it would
				// only fail, and audit, the same rooms again.
				if _, ok := r.serverList(ctx); ok {
					reconcile(ctx)
				} else {
					wait = min(2*wait, recordRepairEvery)
				}
			case pending && !b.now().Before(retryAt):
				reconcile(ctx)
			default:
				if list, ok := r.serverList(ctx); ok {
					r.syncedFromList(list)
					r.repair(ctx, list)
				}
			}
		}
	}
}

// RecordFailure is one own room whose record could not be brought in line
// (FailedRooms): its id, its local key when it is a standing room now or a
// live room made on the page ("" for the whole pass, or a room config no
// longer wants), why, and its kind: FailurePending (a change the server
// has not taken yet; it heals), FailureRefused (the server refused the
// record; it does not heal), FailureAhead (the server holds a newer or
// other record: lever identity records), FailureOrphan (the server holds a
// room with no local file: an operator deletes it, or lever identity
// records takes it), or "".
type RecordFailure struct {
	ID    string `json:"id"`
	Room  string `json:"room,omitempty"`
	Kind  string `json:"kind,omitempty"`
	Error string `json:"error"`
}

// FailedRooms is the standing rooms whose records are failed now, sorted
// by id; nil when the standing rooms are not on records. Doctor shows
// them (row "chat rooms"): a post in such a room tries to bring it in line
// first, and can be refused when that fails, and a room whose server is ahead stays failed until
// the operator's choice (lever identity records).
func (b *Broker) FailedRooms() []RecordFailure {
	r := b.recRooms
	if r == nil {
		return nil
	}
	r.mu.Lock()
	out := make([]RecordFailure, 0, len(r.failed))
	for id, err := range r.failed {
		out = append(out, RecordFailure{ID: id, Kind: failureKind(err), Error: err.Error()})
	}
	r.mu.Unlock()
	for i := range out {
		if out[i].ID == "" {
			continue
		}
		for _, k := range r.standingKeys(func(sr rooms.StandingRoom) bool { return sr.ID == out[i].ID }) {
			out[i].Room = k
		}
		if _, names := r.pageIDs(); out[i].Room == "" && names[out[i].ID] != "" {
			out[i].Room = keyPage + r.hexOf(out[i].ID)
		}
	}
	slices.SortFunc(out, func(x, y RecordFailure) int { return strings.Compare(x.ID, y.ID) })
	return out
}

// maxResignPerPass bounds the re-signs of one repair. A repair runs each
// minute, so this is up to 960 an hour, above the server's record write
// rate (600 an hour); what keeps a rotation under that rate is
// the bound of 512 live and retired records (maxResignPerPass spreads
// them over 32 minutes), and the daily re-sign is spread by each record's
// own time.
const maxResignPerPass = 16

// resign signs again, with the same content, each own live record with
// another member instance that is nearly identity.RecordResign old
// (record rule 9: a reader refuses another owner's record older than
// identity.RecordMaxAge), and puts it (syncOwn, so the puts of the id stay
// ordered). Its server record must be known and in line: nothing is
// signed above a server that is ahead. A room made on the page is
// re-signed under the page lock and a standing room under the set's, so a
// re-sign never puts back what a change wrote.
func (r *recordRooms) resign(ctx context.Context, list map[string]serverRec) []roomFailure {
	due, failed, err := r.rs.records.resignDue(r.trustNow(), r.b.now())
	if err != nil {
		return []roomFailure{{ID: "", Err: err}}
	}
	for i, id := range due {
		if i >= maxResignPerPass {
			break
		}
		// What this pass learned since the list (a put of the repair)
		// first, else the list.
		srv := r.serverOf(id)
		if !srv.Known {
			if srv = list[id]; !srv.Known {
				continue
			}
		}
		rec, err := r.resignOne(id, srv)
		if err != nil {
			r.forget(id)
			err = fmt.Errorf("re-sign: %w", err)
			r.fail(id, err)
			failed = append(failed, roomFailure{ID: id, Err: err})
			continue
		}
		if rec == nil {
			continue
		}
		if _, err := r.syncOwn(ctx, id, srv); err != nil {
			failed = append(failed, roomFailure{ID: id, Err: err})
		}
	}
	return failed
}

// resignOne signs the local record of id again under the lock of its
// kind and returns it; nil when it is no longer due or the server is not
// in line.
func (r *recordRooms) resignOne(id string, srv serverRec) (*identity.Record, error) {
	r.pageMu.Lock()
	defer r.pageMu.Unlock()
	r.rs.mu.Lock()
	defer r.rs.mu.Unlock()
	r.forget(id)
	rec, err := r.rs.records.ownRecord(r.trustNow(), id)
	if err != nil || rec == nil || rec.Deleted || len(rec.OpenInstances()) < 2 {
		return nil, err
	}
	if aheadOf(srv, rec) != nil || srv.Rev != rec.Rev {
		return nil, nil
	}
	w := r.write(srv)
	w.Page = rec.Name != ""
	out, _, err := r.rs.records.signOwn(w, *rec)
	if err != nil {
		return nil, err
	}
	r.wrote(out)
	r.audit("re-sign", id, nil)
	return out, nil
}
