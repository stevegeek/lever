package broker

// Putting own records on the chat server. The local file
// is the truth and the server a replica: syncOwn puts the latest local
// record of an id when the server lacks it or holds a lower rev. The puts
// of one id are ordered by a lock of their own (never pageMu, which no
// network call holds), and each puts the record the file holds then, so an
// older rev is never put after a newer one.
//
// The server refuses two kinds of record by their age (chatserver
// putRecord): a tombstone dated outside its clock skew, and a span of
// another instance that its stored record does not hold and that starts
// outside the skew. Putting the same bytes again would be refused for
// ever, so such a record is signed again first (resignStale): a tombstone
// as a new tombstone at now, a live record with each such span restarted
// at now (open) or dropped (closed: the server never held it, so it holds
// no row). Both are a new rev with the same cut or a later one.
//
// A put that fails is classified: one that passes with time (no answer, a
// 5xx, 429) leaves the room pending and the repair puts it again; a
// refusal (400, 403, 413, 507, ...) is a *putRefusedError; 409 is the
// server ahead (*serverAheadError). Each is kept for the room and shown on
// the page (roomMark) and by doctor (FailedRooms).

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/stevegeek/lever/v2/internal/chatclient"
	"github.com/stevegeek/lever/v2/internal/chatserver"
	"github.com/stevegeek/lever/v2/internal/identity"
)

const (
	// resignAge is how old a tombstone, or a span of another instance the
	// server does not hold, may be when it is put: half the server's skew,
	// so a put that takes a while still lands inside it.
	resignAge = identity.RecordSkew / 2
	// maxOrphanChecks bounds the records one repair fetches to tell a
	// room the server holds with no local file (an orphan) from a
	// tombstone.
	maxOrphanChecks = 32
	// recordPutsHour is the chat server's bound on this instance's record
	// writes an hour; recordPutsBackground is the share of it the records
	// loop uses, so posts and the page keep a third of it whatever the
	// loop has to put (spawn churn).
	recordPutsHour       = chatserver.MaxRecordWrites
	recordPutsBackground = recordPutsHour * 2 / 3
)

// backgroundPutsKey marks the context of the records loop: its puts count
// against recordPutsBackground (put).
type backgroundPutsKey struct{}

// backgroundPuts is ctx for the puts of the records loop.
func backgroundPuts(ctx context.Context) context.Context {
	return context.WithValue(ctx, backgroundPutsKey{}, true)
}

// putsInHour drops the puts older than an hour and counts the rest. The
// caller holds r.mu.
func (r *recordRooms) putsInHour(now time.Time) int {
	i := 0
	for i < len(r.puts) && now.Sub(r.puts[i]) >= time.Hour {
		i++
	}
	r.puts = r.puts[i:]
	return len(r.puts)
}

// PutsThisHour is how many record puts this run tried in the last hour,
// of the chat server's recordPutsHour (doctor).
func (b *Broker) PutsThisHour() int {
	r := b.recRooms
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.putsInHour(b.now())
}

var (
	// errPutRefused is a record the chat server refused for good: a later
	// put of the same record is refused the same way. Match it with
	// errors.Is; the error is a *putRefusedError.
	errPutRefused = errors.New("chat records: the chat server refused the record")
	// errOrphan is a live room the chat server holds for this instance with
	// no local file (refused and reported). Match it with
	// errors.Is; the error is an *orphanError.
	errOrphan = errors.New("chat records: the chat server holds a room this instance has no record of")
	// errRecordBudget is a put not tried, or refused by the server (429),
	// because the record writes of the hour are used. It passes with time
	// (errNotPut wraps it).
	errRecordBudget = errors.New("chat records: the record writes of this hour are used")
)

// putRefusedError is errPutRefused for one id, with the server's answer.
type putRefusedError struct {
	ID     string
	Rev    uint64
	Status int
	Word   string
}

func (e *putRefusedError) Error() string {
	return fmt.Sprintf("%v: %s: %d %s", errPutRefused, e.ID, e.Status, e.Word)
}

func (e *putRefusedError) Is(target error) bool { return target == errPutRefused }

// orphanError is errOrphan for one id.
type orphanError struct {
	ID  string
	Rev uint64
}

func (e *orphanError) Error() string {
	return fmt.Sprintf("%v: %s at rev %d; an operator deletes it (the delete route) or takes it (lever identity records)", errOrphan, e.ID, e.Rev)
}

func (e *orphanError) Is(target error) bool { return target == errOrphan }

// The kinds of a room's failure, as RecordFailure.Kind and the page's mark
// name them.
const (
	FailurePending   = "pending"        // a change here the server has not taken yet; it heals
	FailureRefused   = "server-refused" // the server refused the record; it does not heal
	FailureAhead     = "server-ahead"   // the server holds a newer or other record
	FailureOrphan    = "orphan"         // the server holds a room with no local file
	FailureUnchecked = ""               // anything else (a file, a pass)
)

// failureKind is the kind of a room's failure.
func failureKind(err error) string {
	switch {
	case err == nil:
		return FailureUnchecked
	case errors.Is(err, errServerAhead):
		return FailureAhead
	case errors.Is(err, errPutRefused):
		return FailureRefused
	case errors.Is(err, errOrphan):
		return FailureOrphan
	case errors.Is(err, errNotPut):
		return FailurePending
	}
	return FailureUnchecked
}

// roomMark is how the page marks the own room id: pending (a change the
// server has not taken yet), or the kind of a failure that does not pass
// with time; both zero when the room is in line.
func (r *recordRooms) roomMark(id string) (pending bool, failed string) {
	r.mu.Lock()
	err := r.failed[id]
	r.mu.Unlock()
	switch k := failureKind(err); k {
	case FailurePending:
		return true, ""
	case FailureRefused, FailureAhead:
		return false, k
	}
	return false, ""
}

// lockPut takes the put lock of id and returns its release.
func (r *recordRooms) lockPut(id string) func() {
	r.mu.Lock()
	l := r.putLocks[id]
	if l == nil {
		l = &sync.Mutex{}
		r.putLocks[id] = l
	}
	r.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// putFailure classifies the error of a put of rec.
func (r *recordRooms) putFailure(ctx context.Context, rec *identity.Record, err error) error {
	var ce *chatclient.Error
	if errors.As(err, &ce) && ce.Status == http.StatusTooManyRequests {
		return fmt.Errorf("%w: %w: %w", errNotPut, errRecordBudget, err)
	}
	if !errors.As(err, &ce) || ce.Status >= 500 && ce.Status != http.StatusInsufficientStorage {
		return fmt.Errorf("%w: %w", errNotPut, err)
	}
	if ce.Status == http.StatusConflict {
		// Ahead of the record put; but a write that did not wait for the
		// put lock (a test, or a later rev put meanwhile) may be what the
		// server holds: then the local file is in line or ahead, and the
		// next sync puts it.
		ahead := &serverAheadError{ID: rec.ID, Local: rec.Rev, Server: rec.Rev}
		if s := r.serverRecOf(ctx, rec.ID); s.Known {
			r.forget(rec.ID)
			if cur, rerr := r.record(rec.ID); rerr == nil && cur != nil && aheadOf(s, cur) == nil {
				return fmt.Errorf("%w: %w", errNotPut, err)
			}
			r.serverHas(rec.ID, s, true)
			ahead.Server = s.Rev
		}
		return ahead
	}
	// The word is the server's: bounded here, before an audit line or
	// doctor shows it.
	return &putRefusedError{ID: rec.ID, Rev: rec.Rev, Status: ce.Status, Word: boundedLogin(ce.Word)}
}

// syncOwn puts the latest local record of the own id on the chat server
// when the server lacks it or holds a lower rev, under the id's put lock.
// srv is what the caller learned of the server (a listed repair), or the
// zero value to use what this run knows, asking the server when that is
// nothing. A record the server would refuse for its age is signed again
// first. It returns the local record (nil when there is none) and the
// room's failure, also kept for it: a *serverAheadError, a
// *putRefusedError, or one that passes with time (errNotPut).
func (r *recordRooms) syncOwn(ctx context.Context, id string, srv serverRec) (*identity.Record, error) {
	unlock := r.lockPut(id)
	defer unlock()
	rec, err := r.record(id)
	if err != nil {
		r.fail(id, err)
		return nil, err
	}
	if rec == nil {
		return nil, nil
	}
	if !srv.Known {
		if srv = r.serverOf(id); !srv.Known {
			if srv = r.serverRecOf(ctx, id); !srv.Known {
				err := fmt.Errorf("%w: %w: %s", errNotPut, errServerUnknown, id)
				r.fail(id, err)
				return rec, err
			}
			r.serverHas(id, srv, true)
		}
	}
	if err := aheadOf(srv, rec); err != nil {
		r.fail(id, err)
		return rec, err
	}
	if srv.Rev >= rec.Rev {
		r.ok(id)
		return rec, nil
	}
	var fresh *identity.Record
	if r.mayResign(rec) {
		fresh, err = r.resignStale(ctx, rec, srv)
	}
	if err != nil {
		if !errors.Is(err, errServerAhead) && !errors.Is(err, errNotPut) {
			err = fmt.Errorf("%w: %w", errNotPut, err)
		}
		r.fail(id, err)
		return rec, err
	}
	if fresh != nil {
		rec = fresh
	}
	if err := r.put(ctx, rec.Marshal()); err != nil {
		r.serverUnknown(id)
		err = r.putFailure(ctx, rec, err)
		r.fail(id, err)
		return rec, err
	}
	r.serverHas(id, serverRec{Known: true, Rev: rec.Rev, Digest: rec.DigestHex()}, false)
	r.ok(id)
	return rec, nil
}

// mayResign reports whether rec may be signed again for its age: not when
// the server refused this very rev for another reason than a bad record
// (its caps, an instance it does not serve), which a new rev does not
// cure: it is put again as it is, and the repair does not write a rev a
// minute.
func (r *recordRooms) mayResign(rec *identity.Record) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	var refused *putRefusedError
	return !errors.As(r.failed[rec.ID], &refused) || refused.Rev != rec.Rev || refused.Status == http.StatusBadRequest
}

// staleOther reports whether rec holds a span of another instance that
// starts more than resignAge before now: one the server refuses unless
// its stored record holds it.
func staleOther(rec *identity.Record, self string, now time.Time) bool {
	old := func(s identity.Span) bool { return now.Sub(s.Since) > resignAge }
	for _, m := range rec.Members {
		if m.Instance == self {
			continue
		}
		if old(m.Span) {
			return true
		}
		for _, k := range m.Keys {
			if old(k.Span) {
				return true
			}
		}
		for _, l := range [][]identity.PartySpan{m.Agents, m.People} {
			for _, p := range l {
				if old(p.Span) {
					return true
				}
			}
		}
	}
	return false
}

// resignStale signs the next rev of rec when the server would refuse rec
// for its age, and returns it (nil when rec is put as it is). The server's
// record is read first, with no lock held; the new rev is built from the
// local file under pageMu and the standing set's lock (the locks every
// change of an own record holds), so it takes in any change that ran since
// rec was read. The caller holds the id's put lock, so the server's record
// does not change meanwhile through this broker.
func (r *recordRooms) resignStale(ctx context.Context, rec *identity.Record, srv serverRec) (*identity.Record, error) {
	now := signedNow(r.b.now())
	if rec.Deleted && now.Sub(rec.Time) <= resignAge || !rec.Deleted && !staleOther(rec, r.cfg.Self, now) {
		return nil, nil
	}
	var held *identity.Record
	if !rec.Deleted && srv.Rev > 0 {
		cctx, cancel := context.WithTimeout(ctx, recordCallTimeout)
		raw, err := r.srv.Record(cctx, rec.ID)
		cancel()
		if err != nil {
			return nil, fmt.Errorf("%w: the server's record: %w", errNotPut, err)
		}
		if held, err = identity.ParseRecord(raw); err != nil || held.ID != rec.ID {
			return nil, fmt.Errorf("%w: the server's record of %s does not read", errNotPut, rec.ID)
		}
		if err := aheadOf(serverRec{Known: true, Rev: held.Rev, Digest: held.DigestHex()}, rec); err != nil {
			return nil, err
		}
	}
	r.pageMu.Lock()
	defer r.pageMu.Unlock()
	r.rs.mu.Lock()
	defer r.rs.mu.Unlock()
	prev, err := r.rs.records.ownRecord(r.trustNow(), rec.ID)
	if err != nil {
		return nil, err
	}
	if prev == nil {
		return nil, fmt.Errorf("chat records: %s has no record", rec.ID)
	}
	var next identity.Record
	switch {
	case prev.Deleted && now.Sub(prev.Time) <= resignAge:
		return prev, nil
	case prev.Deleted:
		next = identity.NewTombstone(prev.ID, 1, now, r.trustNow().SelfKey)
	default:
		next = freshen(prev, held, r.cfg.Self, now)
		if sameContent(prev, &next) {
			return prev, nil
		}
	}
	w := r.write(srv)
	w.Page, w.Now = prev.Name != "", now
	out, _, err := r.rs.records.signOwn(w, next)
	if err != nil {
		r.forget(rec.ID)
		return nil, err
	}
	r.wrote(out)
	r.audit("re-sign", rec.ID, nil)
	return out, nil
}

// freshen is rec with every span of another instance that held (the
// server's record; nil when it holds none) does not hold and that starts
// more than resignAge before now made acceptable: an open one starts at
// now, a closed one is dropped (the server never held it, so no row of it
// is there). An entry the server does not hold that starts too early is
// restarted whole: open, from now with its open spans; closed, dropped.
func freshen(rec, held *identity.Record, self string, now time.Time) identity.Record {
	out := cloneRecord(rec)
	old := func(s identity.Span) bool { return now.Sub(s.Since) > resignAge }
	type spanKey struct {
		kind, name string
		since      time.Time
	}
	members := out.Members[:0]
	for _, m := range out.Members {
		if m.Instance == self {
			members = append(members, m)
			continue
		}
		var hm identity.Member
		var hasEntry bool
		if held != nil {
			hm, hasEntry = held.Entry(m.Instance)
		}
		known := map[spanKey]bool{}
		entryKnown := hasEntry && (hm.Since.Equal(m.Since) || m.Span.CarriedFrom(hm.Span, rec.Cut))
		hold := func(kind, name string, s identity.Span) {
			known[spanKey{kind, name, s.Since}] = true
			if (identity.Span{Since: rec.Cut}).CarriedFrom(s, rec.Cut) {
				known[spanKey{kind, name, rec.Cut}] = true // moved up by a raised cut
			}
		}
		if entryKnown {
			for _, k := range hm.Keys {
				hold("k", string(k.Key), k.Span)
			}
			for _, a := range hm.Agents {
				hold("a", a.Name, a.Span)
			}
			for _, p := range hm.People {
				hold("p", p.Name, p.Span)
			}
		}
		restartAll := false
		if !entryKnown && old(m.Span) {
			if !m.Open() {
				continue // never on the server: dropped
			}
			m.Since, restartAll = now, true
		}
		// fix is the span as the server takes it, or false to drop it.
		fix := func(kind, name string, s identity.Span) (identity.Span, bool) {
			if !restartAll && (known[spanKey{kind, name, s.Since}] || !old(s)) {
				return s, true
			}
			if !s.Open() {
				return s, false
			}
			return identity.Span{Since: now}, true
		}
		var keys []identity.KeySpan
		for _, k := range m.Keys {
			if s, ok := fix("k", string(k.Key), k.Span); ok {
				k.Span = s
				keys = append(keys, k)
			}
		}
		m.Keys = keys
		parties := func(kind string, list []identity.PartySpan) []identity.PartySpan {
			var out []identity.PartySpan
			for _, p := range list {
				if s, ok := fix(kind, p.Name, p.Span); ok {
					p.Span = s
					out = append(out, p)
				}
			}
			slices.SortStableFunc(out, func(a, b identity.PartySpan) int {
				if c := strings.Compare(a.Name, b.Name); c != 0 {
					return c
				}
				return a.Since.Compare(b.Since)
			})
			return out
		}
		m.Agents, m.People = parties("a", m.Agents), parties("p", m.People)
		slices.SortStableFunc(m.Keys, func(a, b identity.KeySpan) int { return a.Since.Compare(b.Since) })
		members = append(members, m)
	}
	out.Members = members
	return out
}

// discardPage removes the local file of a room made on the page whose
// first record the chat server refused: an id the server never held (its
// put was refused) and no other change built on (rev 1). It frees its
// name and its place among the rooms; false when the file is not that.
func (r *recordRooms) discardPage(id string) bool {
	r.pageMu.Lock()
	defer r.pageMu.Unlock()
	gone, err := r.rs.records.discardOwn(r.trustNow(), id)
	if err != nil {
		r.b.log.Error("chat records: discard a refused room", "room", id, "err", err)
	}
	if !gone {
		return false
	}
	r.mu.Lock()
	r.epoch++
	delete(r.cache, id)
	delete(r.own, id)
	delete(r.synced, id)
	delete(r.failed, id)
	r.mu.Unlock()
	return true
}

// orphans fails each id the server lists for this instance that has no
// local file and is not a tombstone there (refused and reported). At most maxOrphanChecks records
// are fetched a pass; an id found a tombstone at a rev is not fetched
// again at that rev.
func (r *recordRooms) orphans(ctx context.Context, list map[string]serverRec, local []string) []roomFailure {
	var failed []roomFailure
	checks := 0
	for _, id := range slices.Sorted(maps.Keys(list)) {
		if _, found := slices.BinarySearch(local, id); found {
			continue
		}
		s := list[id]
		r.mu.Lock()
		tomb, seen := r.notOrphan[id]
		at, audited := r.orphanAt[id]
		r.mu.Unlock()
		if seen && tomb == s.Rev {
			continue
		}
		if audited && at == s.Rev {
			// Found and audited at this rev: kept as a failure, not
			// fetched or audited again.
			err := &orphanError{ID: id, Rev: s.Rev}
			r.mu.Lock()
			r.failed[id] = err
			r.mu.Unlock()
			failed = append(failed, roomFailure{ID: id, Err: err})
			continue
		}
		if checks >= maxOrphanChecks {
			break
		}
		checks++
		cctx, cancel := context.WithTimeout(ctx, recordCallTimeout)
		raw, err := r.srv.Record(cctx, id)
		cancel()
		if err != nil {
			continue // asked again at the next pass
		}
		// Only a live record this instance signed is an orphan: a
		// tombstone, or bytes it did not sign (a hostile or broken
		// server), is not this instance's to report.
		rec, perr := identity.ParseRecord(raw)
		if perr != nil || rec.Deleted || !ownSigned(r.trustNow(), id, raw).Signed {
			r.mu.Lock()
			r.notOrphan[id] = s.Rev
			r.mu.Unlock()
			continue
		}
		err = &orphanError{ID: id, Rev: s.Rev}
		r.mu.Lock()
		r.orphanAt[id] = s.Rev
		r.mu.Unlock()
		r.fail(id, err)
		failed = append(failed, roomFailure{ID: id, Err: err})
	}
	return failed
}

// orphanRev is the server's rev of the orphan id; false when id is not one.
func (r *recordRooms) orphanRev(id string) (uint64, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var oe *orphanError
	if errors.As(r.failed[id], &oe) {
		return oe.Rev, true
	}
	return 0, false
}
