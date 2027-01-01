package broker

// Rooms of other owners: the member side. Another
// instance this one pins may own rooms that list this instance: a hub's
// rooms made on its page, or another instance's remote/ rooms with this
// hub's operators. Each minute the join pass lists each pinned owner's
// rooms that list this instance (GET /v1/rooms?owner=), fetches the
// records that changed, verifies each (identity.VerifyRoom as a reader:
// the owner's key is its pin, every pinned entry's open key is its pin,
// this instance's own entry holds only its own keys, the floor of the last
// record seen, and freshness), writes it to joined/<id>.json before it is
// used, and decides from it alone, never from the server's word:
//
//   - agents (join): the owner's pin has a join block; every member
//     instance with an open span is the owner, this instance, or an
//     instance this one pins (whose open key rule 6 held to its pin); the
//     record lists no contact of this instance; this instance's agents in
//     it, with an open span, that join.agents allows take part (a spawned
//     agent only by a span first seen after its spawn: takesPart); at most
//     join.max_rooms rooms, counted in id order;
//   - people (shown on the page): the owner is pinned; the record lists a
//     login of this instance with an open span that remote.allowed_users
//     has; unpinned member instances are allowed, their rows unverified;
//     at most maxShownPerOwner rooms per owner, by id.
//
// The decision is taken again at every use against the record's age, and
// a room that stops passing is left at once, with an audit line. A
// room's local key is "hub:" and its id; its name is derived from the
// owner's id digits and the id's hex (foreignRoomName), never from
// anything the owner wrote. An own party reads the room only from the
// later of its span's start and the time this instance first saw that
// span (so an owner cannot backdate it).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/stevegeek/lever/v2/internal/chatclient"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/rooms"
)

const (
	// keyJoined starts the local key of a room of another owner: the
	// key is keyJoined and the room's id.
	keyJoined = "hub:"
	// roomRecordsJoined is the directory of the floors of other owners'
	// records under the records directory.
	roomRecordsJoined = "joined"
	// joinEvery is how often the join pass runs.
	joinEvery = time.Minute
	// maxJoinedPerOwner bounds the live rooms of one owner a reader keeps;
	// maxShownPerOwner those shown to people.
	maxJoinedPerOwner = 64
	maxShownPerOwner  = 32
	// maxLeftPerOwner bounds the rooms of one owner this instance has left
	// that a pass reads (each keeps its joined file): more than an owner
	// that keeps its own bounds has (maxRetiredRooms, maxRoomsOnPage).
	maxLeftPerOwner = 512
	// maxJoinListPages bounds the list pages read of one owner.
	maxJoinListPages = 4
	// joinedTombstoneKeep is how long a tombstone, or any floor no list
	// names, is kept: a record older than identity.RecordMaxAge is refused
	// anyway (record rule 9), so a floor older than this protects nothing.
	joinedTombstoneKeep = 7 * 24 * time.Hour
	// maxJoinedFile bounds a joined file: a record and its first-seen
	// times.
	maxJoinedFile = 64 << 10
	// maxJoinFetches bounds the records one pass fetches of one owner,
	// and joinOwnerWait the time it spends on one owner (its list and
	// fetches): a slow or hostile server or owner delays that owner only.
	// A record past the budget keeps the last pass's decision.
	maxJoinFetches = 64
	joinOwnerWait  = 30 * time.Second
	// joinBackoffFirst and joinBackoffMost bound the wait before an owner
	// whose list or a fetch failed is read again: it doubles while it
	// fails. Its rooms keep the last pass's decision meanwhile, still
	// checked for age at every use.
	joinBackoffFirst = 2 * time.Minute
	joinBackoffMost  = 32 * time.Minute
	// maxJoinFailed bounds the remembered refusals.
	maxJoinFailed = 4096
)

// joinFailure is a record the join pass refused, by the triple the server
// listed and the resolutions so far: it is not fetched again until the
// server lists another triple for its id or a pin resolves.
type joinFailure struct {
	rev        uint64
	hash, why  string
	resolution uint64
}

// joinBackoff is when an owner is read again, and the wait after that.
type joinBackoff struct {
	next time.Time
	wait time.Duration
}

// failedBefore is why the triple t was refused before, if it was.
func (r *recordRooms) failedBefore(t chatclient.RoomTriple) (string, bool) {
	r.joinMu.Lock()
	defer r.joinMu.Unlock()
	f, ok := r.joinFailed[t.ID]
	if !ok || f.rev != t.Rev || f.hash != t.Hash || f.resolution != r.pins.resolved.Load() {
		return "", false
	}
	return f.why, true
}

// rememberFailure keeps the refusal of t, unless a later clock could take
// it (rule 7: a time ahead).
func (r *recordRooms) rememberFailure(t chatclient.RoomTriple, why string, rule int) {
	if rule == 7 {
		return
	}
	r.joinMu.Lock()
	defer r.joinMu.Unlock()
	if r.joinFailed == nil || len(r.joinFailed) >= maxJoinFailed {
		r.joinFailed = map[string]joinFailure{}
	}
	r.joinFailed[t.ID] = joinFailure{rev: t.Rev, hash: t.Hash, why: why, resolution: r.pins.resolved.Load()}
}

// ownerDue reports whether owner is read this pass, and why not.
func (r *recordRooms) ownerDue(owner string, now time.Time) bool {
	r.joinMu.Lock()
	defer r.joinMu.Unlock()
	w, ok := r.joinWait[owner]
	return !ok || !now.Before(w.next)
}

// ownerResult starts owner's backoff after a failure, or ends it.
func (r *recordRooms) ownerResult(owner string, failed bool, now time.Time) {
	r.joinMu.Lock()
	defer r.joinMu.Unlock()
	if !failed {
		delete(r.joinWait, owner)
		return
	}
	if r.joinWait == nil {
		r.joinWait = map[string]joinBackoff{}
	}
	w := r.joinWait[owner]
	w.wait = min(max(2*w.wait, joinBackoffFirst), joinBackoffMost)
	w.next = now.Add(w.wait)
	r.joinWait[owner] = w
}

// isJoinedKey reports a key of a room of another owner.
func isJoinedKey(k string) bool { return strings.HasPrefix(k, keyJoined) }

// joinedKey is the local key of the room id of another owner.
func joinedKey(id string) string { return keyJoined + id }

// foreignRoomName is how agents, the envelope and the page name a room of
// another owner: the owner's id digits and the id's hex, so neither the
// owner nor the server can give two rooms one name or choose the words.
func foreignRoomName(id string) string {
	owner, ok := ids.RoomOwner(id)
	if !ok {
		return ""
	}
	_, tail, _ := strings.Cut(id, ".r")
	return "hub-" + instanceDigits(owner) + "-" + tail
}

// joinedRoom is one room of another owner as the last pass decided it.
type joinedRoom struct {
	id, owner string
	rec       *identity.Record
	// agents is this instance's agents that take part (the join rule);
	// logins its logins the room is shown to.
	agents, logins []string
	// first is when this instance first saw each own party span:
	// spanKey(party, since) -> time.
	first map[string]time.Time
}

// joinedSnap is the rooms of other owners after one pass.
type joinedSnap struct {
	at    time.Time
	rooms map[string]*joinedRoom // by key
	keys  []string               // sorted by id
	// owners is each pinned owner's account, for doctor.
	owners map[string]JoinedOwner
}

// JoinedOwner is one pinned owner's rooms as the last join pass saw them.
type JoinedOwner struct {
	Instance string `json:"instance"`
	// Listed is the rooms the server listed; Joined those this instance's
	// agents take part in; Shown those shown to people.
	Listed int `json:"listed,omitempty"`
	Joined int `json:"joined,omitempty"`
	Shown  int `json:"shown,omitempty"`
	// Refused counts records that failed verification or a rule, by why.
	Refused map[string]int `json:"refused,omitempty"`
	// Error is why the list could not be read ("" when it was).
	Error string `json:"error,omitempty"`
	// Patterns is what each pattern of the pin's join.agents matches now.
	Patterns []JoinPatternMatch `json:"patterns,omitempty"`
	// Unresolved says the instance is pinned by fingerprint only and its
	// key has not been seen: its records do not verify and no remote/
	// room with it is written until a record it owns that lists this
	// instance shows the key, or config gives its card.
	Unresolved bool `json:"unresolved,omitempty"`
}

// JoinPatternMatch is one pattern of a join.agents ("*", template:<name>)
// and the agents it matches now: their count, the first
// maxPatternAgents names, and how many have no remote/ room with the
// instance yet: Bounds counts those held back by a bound of roomset.go, by
// its words, and NextFree is when the next deleted room frees its place
// (RFC 3339), set with boundDeleted.
type JoinPatternMatch struct {
	Entry  string   `json:"entry"`
	Count  int      `json:"count"`
	Agents []string `json:"agents,omitempty"`
	NoRoom int      `json:"no_room,omitempty"`

	Bounds   map[string]int `json:"bounds,omitempty"`
	NextFree string         `json:"next_free,omitempty"`
}

// maxPatternAgents bounds the names of one JoinPatternMatch.
const maxPatternAgents = 8

// spanKey names an own party span in a joined file.
func spanKey(p ids.Party, since time.Time) string {
	return p.Kind + ":" + p.Name + "@" + identity.FormatSignedTime(since)
}

// joinedFile is joined/<id>.json: the last verified record of the id (the
// rev and cut floor of record rule 8) and the first-seen times.
type joinedFile struct {
	V      int               `json:"v"`
	Record json.RawMessage   `json:"record"`
	First  map[string]string `json:"first,omitempty"`
}

func (r *recordRooms) joinedDir() string {
	return filepath.Join(filepath.Dir(r.rs.records.own), roomRecordsJoined)
}

// openJoinedDir makes joined/ (0700) when missing and checks it. With an
// unreadable directory no room of another owner is joined.
func (r *recordRooms) openJoinedDir() (string, error) {
	d := r.joinedDir()
	if err := os.Mkdir(d, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", fmt.Errorf("chat records: %w", err)
	}
	if err := checkPrivateDir(d); err != nil {
		return "", err
	}
	return d, nil
}

// readJoined reads the floor of id; nil, nil when there is none. The
// record is parsed (rules 1 to 3) only: it is verified again before use.
func readJoined(dir, id string) (*identity.Record, []byte, map[string]time.Time, error) {
	b, err := readPrivateFile(filepath.Join(dir, id+".json"), maxJoinedFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil, nil
	}
	if err != nil {
		return nil, nil, nil, err
	}
	var f joinedFile
	if err := json.Unmarshal(b, &f); err != nil || f.V != 1 {
		return nil, nil, nil, fmt.Errorf("%w: joined/%s.json", errRecordFile, id)
	}
	rec, err := identity.ParseRecord(f.Record)
	if err != nil || rec.ID != id {
		return nil, nil, nil, fmt.Errorf("%w: joined/%s.json", errRecordFile, id)
	}
	first := map[string]time.Time{}
	for k, v := range f.First {
		if t, err := identity.ParseSignedTime(v); err == nil {
			first[k] = t
		}
	}
	return rec, []byte(f.Record), first, nil
}

func writeJoined(dir, id string, raw []byte, first map[string]time.Time) error {
	f := joinedFile{V: 1, Record: raw, First: map[string]string{}}
	for k, t := range first {
		f.First[k] = identity.FormatSignedTime(t)
	}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return writePrivateFile(dir, filepath.Join(dir, id+".json"), b)
}

// listOwner is the server's triples of owner's rooms that list this
// instance, by id; ok false when the list could not be read whole.
func (r *recordRooms) listOwner(ctx context.Context, owner string) ([]chatclient.RoomTriple, error) {
	ctx, cancel := context.WithTimeout(ctx, recordCallTimeout)
	defer cancel()
	var out []chatclient.RoomTriple
	after := ""
	for range maxJoinListPages {
		page, more, err := r.srv.Rooms(ctx, owner, after)
		if err != nil {
			return nil, err
		}
		for _, t := range page {
			if o, ok := ids.RoomOwner(t.ID); ok && o == owner {
				out = append(out, t)
			}
		}
		if !more || len(page) == 0 {
			break
		}
		after = page[len(page)-1].ID
	}
	slices.SortFunc(out, func(a, b chatclient.RoomTriple) int { return strings.Compare(a.ID, b.ID) })
	return slices.CompactFunc(out, func(a, b chatclient.RoomTriple) bool { return a.ID == b.ID }), nil
}

// fetchRecord is the server's record of id, verified as a reader against
// the floor; the key of a fingerprint pin seen in it is resolved first
// (pins.go), so a record of an owner whose key this instance has not seen
// yet can verify.
func (r *recordRooms) fetchRecord(ctx context.Context, id string, floor *identity.Record) (*identity.Record, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, recordCallTimeout)
	raw, err := r.srv.Record(ctx, id)
	cancel()
	if err != nil {
		return nil, nil, err
	}
	pre, err := identity.ParseRecord(raw)
	if err != nil {
		return nil, nil, err
	}
	// The server answers for the id asked: another
	// room's record would be judged under this owner's join and written
	// as a floor that never reads again.
	if pre.ID != id {
		return nil, nil, errOtherRecord
	}
	r.pins.learnFrom(pre)
	rec, err := identity.VerifyRoom(raw, r.trustNow(), identity.VerifyCheck{Now: r.b.now(), Floor: floor, Reader: true})
	if err != nil {
		return nil, nil, err
	}
	return rec, raw, nil
}

// errOtherRecord is a record served for an id that is not its own.
var errOtherRecord = errors.New("chat records: the server answered with the record of another id")

// joinPass is one pass over every pinned owner. An owner whose list cannot
// be read keeps the rooms of the last pass, which are still checked for
// age at every use.
func (r *recordRooms) joinPass(ctx context.Context) {
	if r.b.chatOn() != nil {
		return
	}
	dir, err := r.openJoinedDir()
	if err != nil {
		r.b.audit("rooms", "broker", "error", "chat records: joined rooms: "+err.Error())
		r.setJoined(&joinedSnap{at: r.b.now(), rooms: map[string]*joinedRoom{}, owners: map[string]JoinedOwner{}})
		return
	}
	prev := r.foreign.Load()
	now := r.b.now()
	next := &joinedSnap{at: now, rooms: map[string]*joinedRoom{}, owners: map[string]JoinedOwner{}}
	listed := map[string]bool{}
	// keepPrev keeps the last pass's decision for owner's room id ("":
	// every room of owner), and returns the room kept.
	keepPrev := func(owner, id string) *joinedRoom {
		if prev == nil {
			return nil
		}
		for k, jr := range prev.rooms {
			if jr.owner == owner && (id == "" || jr.id == id) {
				next.rooms[k] = jr
				listed[jr.id] = true
				if id != "" {
					return jr
				}
			}
		}
		return nil
	}
	for _, owner := range r.pins.all() {
		st := JoinedOwner{Instance: owner}
		if !r.ownerDue(owner, now) {
			// A failure in an earlier pass: read again after its backoff.
			st.Error = "waiting after a failed read"
			if p := prev; p != nil {
				if o, ok := p.owners[owner]; ok && o.Error != "" {
					st.Error = o.Error
				}
			}
			st.Unresolved = r.pins.unresolved(owner)
			next.owners[owner] = st
			keepPrev(owner, "")
			continue
		}
		octx, cancel := context.WithTimeout(ctx, joinOwnerWait)
		triples, err := r.listOwner(octx, owner)
		if err != nil {
			cancel()
			r.ownerResult(owner, true, now)
			st.Error = err.Error()
			st.Unresolved = r.pins.unresolved(owner)
			next.owners[owner] = st
			keepPrev(owner, "")
			continue
		}
		st.Listed = len(triples)
		refuse := func(why string) {
			if st.Refused == nil {
				st.Refused = map[string]int{}
			}
			st.Refused[why]++
		}
		live, left, joinedN, shownN, fetches, troubled := 0, 0, 0, 0, 0, false
		// kept counts a room whose last decision stands this pass, within
		// the caps: past them it is not kept.
		kept := func(id string) {
			jr := keepPrev(owner, id)
			if jr == nil {
				return
			}
			j := r.joins[owner]
			if len(jr.agents) > 0 && joinedN >= j.MaxRooms || len(jr.logins) > 0 && shownN >= maxShownPerOwner {
				delete(next.rooms, joinedKey(id))
				return
			}
			live++
			if len(jr.agents) > 0 {
				joinedN++
			}
			if len(jr.logins) > 0 {
				shownN++
			}
		}
		for _, t := range triples {
			// Before the caps: a listed room keeps its file, whose first-seen
			// times keep a later agent out of an earlier one's span.
			listed[t.ID] = true
			if live >= maxJoinedPerOwner {
				refuse("cap")
				continue
			}
			if left >= maxLeftPerOwner {
				refuse("left cap")
				continue
			}
			floor, floorRaw, first, err := readJoined(dir, t.ID)
			if err != nil {
				refuse("file")
				continue
			}
			// Counted from the file, so one that no longer verifies (its
			// owner re-signs no room all others left) counts too.
			wasLeft := floor != nil && r.leftRoom(floor)
			if wasLeft {
				left++
			}
			var rec *identity.Record
			var raw []byte
			fetched := false
			if floor != nil && floor.Rev == t.Rev && floor.DigestHex() == t.Hash {
				// Unchanged: verified again with the trust of now. A key
				// in it may resolve a fingerprint pin config changed
				// since (a rotation), as a fetched record's does.
				r.pins.learnFrom(floor)
				rec, err = identity.VerifyRoom(floorRaw, r.trustNow(), identity.VerifyCheck{Now: now, Reader: true})
				raw = floorRaw
			} else if why, failed := r.failedBefore(t); failed {
				refuse(why)
				continue
			} else if fetches >= maxJoinFetches {
				refuse("fetch budget")
				kept(t.ID)
				continue
			} else {
				fetches++
				fetched = true
				rec, raw, err = r.fetchRecord(octx, t.ID, floor)
			}
			if err != nil {
				var ce *chatclient.Error
				why, rule := "fetch", identity.RecordRule(err)
				switch {
				case errors.As(err, &ce) && ce.Status == http.StatusNotFound:
					why = "gone"
				case errors.Is(err, errOtherRecord):
					why = "another id's record"
				case rule != 0:
					why = fmt.Sprintf("rule %d", rule)
					if errors.Is(err, identity.ErrEqualRev) {
						r.b.audit("rooms", "broker", "deny", "chat records: "+t.ID+": the server offers another record at the floor's rev; refused")
					}
				}
				refuse(why)
				switch {
				case why == "fetch":
					troubled = true
					kept(t.ID)
				case fetched:
					r.rememberFailure(t, why, rule)
				}
				continue
			}
			// A room this instance has left (a destroyed agent's remote/
			// room, kept for its owner) takes no place of a live one.
			isLeft := r.leftRoom(rec)
			switch {
			case isLeft && !wasLeft:
				left++
			case !isLeft && wasLeft:
				left--
			}
			if !isLeft && !rec.Deleted {
				live++
			}
			before := maps.Clone(first)
			if first == nil {
				first = map[string]time.Time{}
			}
			// Each own span the record holds keeps its first-seen time; an
			// open one seen now for the first time gets one. A key of a
			// span the record no longer holds goes, so the
			// file stays within the record's bounds and maxJoinedFile.
			held := map[string]bool{}
			if self, ok := rec.Entry(r.cfg.Self); ok {
				note := func(kind string, sps []identity.PartySpan) {
					for _, sp := range sps {
						party := ids.Party{Kind: kind, Instance: r.cfg.Self, Name: sp.Name}
						k := spanKey(party, sp.Since)
						held[k] = true
						if floor != nil && first[k].IsZero() {
							// Moved up by a raised cut: seen since it first was.
							for _, was := range floor.PartySpans(party) {
								if sp.Span.CarriedFrom(was, rec.Cut) {
									first[k] = first[spanKey(party, was.Since)]
								}
							}
						}
						if sp.Open() && first[k].IsZero() {
							first[k] = signedNow(now)
						}
					}
				}
				note(ids.KindAgent, self.Agents)
				note(ids.KindUser, self.People)
			}
			maps.DeleteFunc(first, func(k string, _ time.Time) bool { return !held[k] })
			if floor == nil && isLeft && len(held) == 0 {
				// It never listed a party of this instance: nothing is read
				// from it, so no file; not fetched again until it changes.
				left--
				refuse("not a member")
				r.rememberFailure(t, "not a member", 0)
				continue
			}
			// The floor is on disk before the record is used; a file that
			// would not change is not written again.
			if floor == nil || !bytes.Equal(raw, floorRaw) || !maps.EqualFunc(first, before, time.Time.Equal) {
				if err := writeJoined(dir, t.ID, raw, first); err != nil {
					refuse("file")
					continue
				}
			}
			jr := &joinedRoom{id: t.ID, owner: owner, rec: rec, first: first}
			agents, logins, why := r.joinRule(rec, owner, first, now)
			if why != "" {
				refuse(why)
			}
			if len(agents) > 0 {
				if j, ok := r.joins[owner]; ok && joinedN < j.MaxRooms {
					jr.agents = agents
					joinedN++
				} else {
					refuse("max_rooms")
				}
			}
			if len(logins) > 0 {
				if shownN < maxShownPerOwner {
					jr.logins = logins
					shownN++
				} else {
					refuse("shown cap")
				}
			}
			if len(jr.agents) > 0 || len(jr.logins) > 0 {
				next.rooms[joinedKey(t.ID)] = jr
			}
		}
		cancel()
		r.ownerResult(owner, troubled, now)
		st.Joined, st.Shown = joinedN, shownN
		st.Unresolved = r.pins.unresolved(owner)
		next.owners[owner] = st
	}
	r.pruneJoined(dir, listed, now)
	r.setJoined(next)
}

// pruneJoined removes the floors no list named whose record is older than
// joinedTombstoneKeep (a tombstone is kept 7 days).
func (r *recordRooms) pruneJoined(dir string, listed map[string]bool, now time.Time) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || listed[id] || !ids.ValidRoom(id) {
			continue
		}
		rec, _, _, err := readJoined(dir, id)
		if err == nil && rec != nil && now.Sub(rec.Time) > joinedTombstoneKeep {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// setJoined stores the pass's rooms and audits each room joined or left by
// this instance's agents.
func (r *recordRooms) setJoined(next *joinedSnap) {
	next.keys = slices.Sorted(maps.Keys(next.rooms))
	prev := r.foreign.Swap(next)
	was := map[string]bool{}
	if prev != nil {
		for k, jr := range prev.rooms {
			was[k] = len(jr.agents) > 0
		}
	}
	for _, k := range next.keys {
		if prev != nil {
			if old := prev.rooms[k]; old != nil && old.rec != nil && next.rooms[k].rec != nil && next.rooms[k].rec.Cut.After(old.rec.Cut) {
				// Its owner cleared the history: the page reads it again.
				r.b.publishChat(ChatEvent{Kind: "message", Room: next.rooms[k].id, FromKind: partySystem})
			}
		}
		if jr := next.rooms[k]; len(jr.agents) > 0 && !was[k] {
			r.b.audit("rooms", "broker", "allow", "chat rooms: joined "+foreignRoomName(jr.id)+" of instance "+jr.owner, "agents", strings.Join(jr.agents, ","))
		}
	}
	for k, in := range was {
		if jr := next.rooms[k]; in && (jr == nil || len(jr.agents) == 0) {
			r.b.audit("rooms", "broker", "allow", "chat rooms: left "+foreignRoomName(strings.TrimPrefix(k, keyJoined))+": it no longer passes the join rule")
		}
	}
}

// leftRoom reports whether rec is a live room with no open entry of this
// instance.
func (r *recordRooms) leftRoom(rec *identity.Record) bool {
	self, ok := rec.Entry(r.cfg.Self)
	return !rec.Deleted && !(ok && self.Open())
}

// whyEarlierSpan is takesPart's reason for a spawned agent whose name an
// earlier agent had.
const whyEarlierSpan = "span before spawn"

// takesPart reports whether the join of owner lists agent now and, for a
// spawned agent, whether this instance first saw its open span in rec after
// it was spawned: a span of an earlier agent of that name is not its own
// (whyEarlierSpan). The standing set alone says which agents are spawned.
func (r *recordRooms) takesPart(rec *identity.Record, owner string, first map[string]time.Time, agent string) (ok bool, why string) {
	s := r.set()
	if s == nil || !s.Joins(owner, agent) {
		return false, ""
	}
	if !s.Spawned(agent) {
		return true, ""
	}
	ar, found := r.b.workers.record(agent)
	if !found {
		return false, "" // destroyed since the set was built
	}
	p := ids.Party{Kind: ids.KindAgent, Instance: r.cfg.Self, Name: agent}
	for _, sp := range rec.PartySpans(p) {
		if sp.Open() {
			if first[spanKey(p, sp.Since)].Before(ar.CreatedAt) {
				return false, whyEarlierSpan
			}
			return true, ""
		}
	}
	return false, ""
}

// joinRule decides one verified record of owner at now, whose own spans
// were first seen at first: this instance's agents that take part, its
// logins it is shown to, and why agents, or one of them, do not take part
// ("" when they do or the owner has no join).
func (r *recordRooms) joinRule(rec *identity.Record, owner string, first map[string]time.Time, now time.Time) (agents, logins []string, why string) {
	switch {
	case rec.Deleted:
		return nil, nil, ""
	case now.Sub(rec.Time) > identity.RecordMaxAge:
		return nil, nil, "stale"
	}
	self, ok := rec.Entry(r.cfg.Self)
	if !ok || !self.Open() {
		return nil, nil, "not a member"
	}
	isContact := func(l string) bool { return r.policy.Tier(l) == rooms.TierContact }
	for _, p := range self.People {
		if isContact(p.Name) {
			// A record that lists a contact has no other member instance
			// (1.4): refused whole.
			return nil, nil, "contact"
		}
	}
	for _, p := range self.People {
		if p.Open() && r.policy.Tier(p.Name) != "" && !slices.Contains(logins, p.Name) {
			logins = append(logins, p.Name)
		}
	}
	if _, hasJoin := r.joins[owner]; !hasJoin {
		return nil, logins, ""
	}
	pins := r.trustNow().Pins
	for _, inst := range rec.OpenInstances() {
		if inst == owner || inst == r.cfg.Self {
			continue
		}
		if _, pinned := pins[inst]; !pinned {
			return nil, logins, "unpinned member"
		}
	}
	for _, a := range self.Agents {
		if !a.Open() || slices.Contains(agents, a.Name) {
			continue
		}
		if ok, no := r.takesPart(rec, owner, first, a.Name); ok {
			agents = append(agents, a.Name)
		} else if no != "" {
			why = no
		}
	}
	return agents, logins, why
}

// joinedRoomOf is the room of the key as the last pass decided it, while
// its record is fresh, with only the agents that still take part (one
// destroyed or sealed since is out at once); nil otherwise.
func (r *recordRooms) joinedRoomOf(key string) *joinedRoom {
	snap := r.foreign.Load()
	if snap == nil {
		return nil
	}
	jr := snap.rooms[key]
	if jr == nil || jr.rec.Deleted || r.b.now().Sub(jr.rec.Time) > identity.RecordMaxAge {
		return nil
	}
	left := func(a string) bool {
		ok, _ := r.takesPart(jr.rec, jr.owner, jr.first, a)
		return !ok
	}
	if !slices.ContainsFunc(jr.agents, left) {
		return jr
	}
	now := *jr
	now.agents = slices.DeleteFunc(slices.Clone(jr.agents), left)
	if len(now.agents) == 0 && len(now.logins) == 0 {
		return nil
	}
	return &now
}

// joinedRecord is the verified record of the room id of another owner, as
// the last pass kept it; nil when none.
func (r *recordRooms) joinedRecord(id string) *identity.Record {
	if jr := r.joinedRoomOf(joinedKey(id)); jr != nil {
		return jr.rec
	}
	return nil
}

// joinedKeys is the keys of the rooms of other owners, by id, that keep
// says yes to.
func (r *recordRooms) joinedKeys(keep func(*joinedRoom) bool) []string {
	snap := r.foreign.Load()
	if snap == nil {
		return nil
	}
	var out []string
	for _, k := range snap.keys {
		if jr := r.joinedRoomOf(k); jr != nil && keep(jr) {
			out = append(out, k)
		}
	}
	return out
}

// joinedMembers is the own parties of a joined room: its agents, then its
// logins.
func (jr *joinedRoom) members() []rooms.Party {
	var out []rooms.Party
	for _, a := range jr.agents {
		out = append(out, rooms.Agent(a))
	}
	for _, l := range jr.logins {
		out = append(out, rooms.User(l))
	}
	return out
}

// joinedMay is May for a room of another owner: a member posts and reads.
func (r *recordRooms) joinedMay(p rooms.Party, act rooms.Action, key string) bool {
	jr := r.joinedRoomOf(key)
	if jr == nil || (act != rooms.Post && act != rooms.Read) {
		return false
	}
	return slices.Contains(jr.members(), normLocal(p))
}

// joinedBound is p's read bound in a joined room: the later of its open
// span's start and the time this instance first saw that span. A party
// with no open span reads nothing (now).
func (r *recordRooms) joinedBound(key string, p rooms.Party) time.Time {
	jr := r.joinedRoomOf(key)
	if jr == nil {
		return r.b.now()
	}
	ip := r.idParty(p)
	for _, sp := range jr.rec.PartySpans(ip) {
		if sp.Open() {
			b := sp.Since
			if f := jr.first[spanKey(ip, sp.Since)]; f.After(b) {
				b = f
			}
			return b
		}
	}
	return r.b.now()
}

// patterns is what each pattern in the join of owner matches now.
func (r *recordRooms) patterns(owner string) []JoinPatternMatch {
	s := r.set()
	if s == nil {
		return nil
	}
	r.mu.Lock()
	bounded := r.bounded
	r.mu.Unlock()
	var out []JoinPatternMatch
	j := r.joins[owner]
	for _, e := range j.Agents {
		if !rooms.JoinPattern(e) {
			continue
		}
		all := s.JoinMatches(e)
		m := JoinPatternMatch{Entry: e, Count: len(all), Agents: all[:min(len(all), maxPatternAgents)]}
		for _, a := range all {
			id := ids.Room(r.cfg.Self, ids.RemoteSlot(a, owner))
			rec, err := r.record(id)
			if len(j.Operators) == 0 || err == nil && rec != nil && !rec.Deleted {
				continue
			}
			m.NoRoom++
			if b := bounded[id]; b != "" {
				if m.Bounds == nil {
					m.Bounds = map[string]int{}
				}
				m.Bounds[b]++
				if n, next := r.nextFreed(); b == boundDeleted && n > 0 {
					m.NextFree = next.Format(time.RFC3339)
				}
			}
		}
		out = append(out, m)
	}
	return out
}

// JoinedRooms is each pinned owner's account of the last join pass, by
// owner, with what its join's patterns match now; nil when there was none.
func (b *Broker) JoinedRooms() []JoinedOwner {
	if b.recRooms == nil {
		return nil
	}
	snap := b.recRooms.foreign.Load()
	if snap == nil {
		return nil
	}
	var out []JoinedOwner
	for _, o := range slices.Sorted(maps.Keys(snap.owners)) {
		jo := snap.owners[o]
		jo.Patterns = b.recRooms.patterns(o)
		out = append(out, jo)
	}
	return out
}

// runJoins is the join loop: a pass at start and every joinEvery, until
// the broker's background work ends.
func (b *Broker) runJoins() {
	defer b.recJob.Done()
	t := time.NewTicker(joinEvery)
	defer t.Stop()
	first := time.NewTimer(recordWaitEvery)
	defer first.Stop()
	for {
		select {
		case <-b.recStop:
			return
		case <-b.background().Done():
			return
		case <-first.C:
			if b.chatOn() != nil {
				first.Reset(recordWaitEvery)
				continue
			}
		case <-t.C:
		}
		b.recRooms.joinPass(b.background())
	}
}
