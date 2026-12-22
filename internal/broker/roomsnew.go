package broker

// Standing rooms on room records (design 4.1 to 4.3, package W7a). The
// rooms config wants (rooms.Standing over config and the registry) are real
// rooms on the chat server: each has an owner-signed record, written by
// this broker at the room's first row that is not a system row (lazy) and
// brought in line with config by a reconcile at start and after every
// change of the registry; its rows are signed by this broker and read back
// through verifyMessage against that record.
//
// recordRooms answers every room question (roomsiface.go) with the answers
// of the rooms table for the same config. The standing questions (dm:,
// agent: and configured room: keys) come from the standing set, rebuilt
// whenever the registry changed (agentRegistry.gen), so a seal, a destroy or
// a lost reach takes effect at the next question, as it did in the table.
// The room keys stay the table's, so no caller changes; only roomID maps a
// standing key to its new id, ids.Room(self, slot). Rooms made on the page
// are records too (roomspage.go, W8): keys "page:<hex>" of the ids
// ids.Room(self, ids.PageSlot(random)), and a retired standing room, which
// operators still read, is listed as "rec:<hex>". The config policy (Tier,
// Handle, Pin) and the joins are still the table's until W9. A config with
// a shared room or a hub join is not one this type takes (newRecordRooms
// refuses it): those need a central server, where the table still answers.
// A hub that runs its own chat server (chat.serve) has no standing rooms:
// only rooms made on its page, with member instances it pins.
//
// Before W9 turns records required on (t2098-w7a-review.md, list at its
// end), W9 must still:
//
//  1. W9: wire SpanOpen, the skew guard and the pin rules for rows of other
//     instances (hubs on another's server and the central-client path
//     still use the table and the old feed), and the member side of rooms
//     a hub makes (an instance's own checks on the hub's records).
//  2. W9: remote/ rooms (standingConfig sets no Remote) and the 24 hour
//     re-sign of rooms with another member.
//  3. W9: lever identity records (the remedy errServerAhead names) and the
//     doctor rows over FailedRooms and RoomsOff.
//  4. Upgrade (5.3): every standing room has a new id, so rows, marks,
//     queued deliveries and files of alpha.6 ids are unreachable until
//     5.3's refusal or import lands; nothing may be released in between.
//  5. W9: confirm that a key rotation always restarts the broker (trust is
//     built once, at start).

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
)

// errNotPut is a record written here that the chat server did not take
// (yet): the repair puts it again.
var errNotPut = errors.New("the record was not put on the chat server")

// recordRooms is the broker's rooms with the standing rooms on records.
type recordRooms struct {
	b     *Broker
	table *rooms.Table // the config policy
	cfg   rooms.StandingConfig
	// hub is a hub on its own chat server: no standing rooms, only rooms
	// made on its page.
	hub   bool
	rs    *roomSet
	srv   RecordServer
	trust identity.Trust
	// pinNames is the local name of each pinned instance, for the page.
	pinNames map[string]string
	cur      atomic.Pointer[standingSnap] // set's cache
	// pageMu orders the changes of rooms made on the page (roomspage.go):
	// each from its checks to its local write. No network call is made
	// under it: the puts are ordered per room by putLocks (syncOwn).
	pageMu sync.Mutex

	mu sync.Mutex
	// cache is the verified local record of each id read since its last
	// write. It never goes back to a lower rev than it holds (wrote).
	cache map[string]*identity.Record
	// synced is the server's record of each id as this run last learned it
	// (a listed repair, a fetch, a put that succeeded). An id missing here
	// is one whose server state is not known since the start: a write or a
	// post there asks the server first (S3, S8 of t2098-w7a-review.md), so
	// a record the server lacks after a crash between the file and the PUT
	// is put again, and nothing is signed above a server that is ahead.
	synced map[string]serverRec
	epoch  uint64 // counts writes and forgets: a read that raced one is not cached
	// own is the live own records by id (their names and cuts), kept by
	// every write (wrote) and read again after each reconcile (rescan): the
	// list of rooms made on the page and of retired standing rooms.
	own map[string]ownInfo
	// failed is the rooms the last reconcile, repair or post could not
	// bring in line, with why: audited, shown by FailedRooms, and tried
	// again by the records loop. "" is a whole pass. A room whose server
	// is ahead (*serverAheadError) refuses every post until a repair finds
	// it in line again.
	failed map[string]error
	// putLocks orders the puts of each own id (syncOwn).
	putLocks map[string]*sync.Mutex
	// tombs is the own tombstones by id, with their times: kept by wrote
	// and rescan, counted against maxTombstonesForNew.
	tombs map[string]time.Time
	// notOrphan is the ids the server lists with no local file that were
	// found tombstones there, at the rev listed (orphans).
	notOrphan map[string]uint64
}

var _ brokerRooms = (*recordRooms)(nil)

// standingConfig is the standing part of a rooms config. It refuses what
// only a central server has: a shared room, a hub, pins of other instances.
func standingConfig(self string, c rooms.Config) (rooms.StandingConfig, error) {
	if c.NoManager || c.Hub != nil || c.SharedServer != "" {
		return rooms.StandingConfig{}, errors.New("rooms on records: a hub, or a central server's rooms, are the rooms table's until W9")
	}
	sc := rooms.StandingConfig{Self: self, Manager: c.Manager, Workers: slices.Clone(c.Workers),
		Operators: slices.Clone(c.Operators), RoomContacts: slices.Clone(c.RoomContacts)}
	if len(c.Contacts) > 0 {
		sc.Contacts = map[string][]string{}
		for l, a := range c.Contacts {
			sc.Contacts[l] = slices.Clone(a)
		}
	}
	for _, n := range c.Named {
		if n.Shared != nil {
			return rooms.StandingConfig{}, fmt.Errorf("rooms on records: room %q is shared: the rooms table's until W9", n.Name)
		}
		sc.Named = append(sc.Named, rooms.StandingNamed{Name: n.Name, Members: slices.Clone(n.Members), People: slices.Clone(n.People)})
	}
	return sc, nil
}

// checkInstance stands for this instance in CheckStandingRooms: the ids it
// makes are thrown away, so any valid instance id will do.
const checkInstance = "00000000-0000-4000-8000-000000000000"

// CheckStandingRooms reports whether the standing rooms of c can be built:
// what newRecordRooms refuses besides the rooms table's own checks (a
// shared room or a hub, which need a central server until W9, and
// rooms.Standing's bounds, such as a named room of more than
// rooms.MaxRoomParties members). brokerctl calls it at start where the
// standing rooms are on records, so such a config stops the start with
// this error instead of leaving the broker with no rooms.
func CheckStandingRooms(c rooms.Config) error {
	sc, err := standingConfig(checkInstance, c)
	if err != nil {
		return err
	}
	_, err = rooms.Standing(sc, nil)
	return err
}

// newRecordRooms builds the rooms of a broker with records: the table for
// page rooms and policy, and the standing set over the registry. Any error
// leaves the broker with no rooms (fail closed).
func (b *Broker) newRecordRooms(c rooms.Config, cr *ChatRecords) (*recordRooms, error) {
	if b.chatID == nil || cr.Server == nil {
		return nil, errors.New("rooms on records: no identity or no record server")
	}
	// A hub on its own chat server: no manager, no standing room.
	hub := c.NoManager && c.Hub == nil && c.SharedServer == ""
	sc := rooms.StandingConfig{Self: b.chatID.ID(), Operators: slices.Clone(c.Operators)}
	if !hub {
		var err error
		if sc, err = standingConfig(b.chatID.ID(), c); err != nil {
			return nil, err
		}
		if _, err := rooms.Standing(sc, spawnedRegistry{b}); err != nil {
			return nil, err
		}
	}
	// No room book: rooms made on the page are records here.
	t, err := rooms.New(c, spawnedRegistry{b}, nil, nil)
	if err != nil {
		return nil, err
	}
	recs, err := openRoomRecords(cr.Dir)
	if err != nil {
		return nil, err
	}
	trust := identity.Trust{Self: b.chatID.ID(), SelfKey: b.chatID.PublicKey(), PinHistory: cr.PinHistory}
	for _, k := range cr.Retired.Keys {
		// A rotation that stopped between retired.json and the key leaves
		// the current key listed: it is not retired (t2098-w4-w6-review.md,
		// S5).
		if !bytes.Equal(k.Key, trust.SelfKey) {
			trust.Retired.Keys = append(trust.Retired.Keys, k)
		}
	}
	for _, p := range cr.Pins {
		if p.ID == trust.Self || !ids.ValidInstance(p.ID) {
			return nil, fmt.Errorf("rooms on records: the pin of %q is not another instance's", p.ID)
		}
		if trust.Pins == nil {
			trust.Pins = map[string]ed25519.PublicKey{}
		}
		trust.Pins[p.ID] = slices.Clone(p.Key)
	}
	r := &recordRooms{b: b, table: t, cfg: sc, hub: hub, rs: newRoomSet(nil, recs), srv: cr.Server, trust: trust,
		pinNames: maps.Clone(cr.PinNames), own: map[string]ownInfo{},
		cache: map[string]*identity.Record{}, synced: map[string]serverRec{}, failed: map[string]error{},
		putLocks: map[string]*sync.Mutex{}, tombs: map[string]time.Time{}, notOrphan: map[string]uint64{}}
	r.rs.fresh = r.set
	if r.set() == nil {
		return nil, errors.New("rooms on records: the standing rooms cannot be built")
	}
	r.rescan()
	return r, nil
}

// standingSnap is a standing set and the registry generation it was built
// at.
type standingSnap struct {
	set *rooms.StandingSet
	gen uint64
}

// set is the standing set now: rebuilt when the registry changed since it
// was built (the generation is read before the build, so a change during
// it builds again at the next call). nil only when config is one
// rooms.Standing refuses (brokerctl refuses it at start with
// CheckStandingRooms, and newRecordRooms builds it once), which refuses
// every standing question. It takes no lock of the room set, so no
// question waits for a record write.
func (r *recordRooms) set() *rooms.StandingSet {
	if r.hub {
		return noStanding
	}
	g := r.b.workers.gen.Load()
	if snap := r.cur.Load(); snap != nil && snap.gen == g {
		return snap.set
	}
	s, err := rooms.Standing(r.cfg, spawnedRegistry{r.b})
	if err != nil {
		r.b.log.Error("rooms on records: the standing rooms cannot be built; every standing room is refused", "err", err)
		return nil
	}
	r.cur.Store(&standingSnap{set: s, gen: g})
	return s
}

// noStanding is a hub's standing set: no room.
var noStanding = &rooms.StandingSet{}

// The key of each standing slot: the table's keys stay the broker's.

func (r *recordRooms) standingID(key string) (string, bool) {
	self := r.cfg.Self
	switch {
	case strings.HasPrefix(key, "dm:"):
		agent, login, ok := rooms.ParseDM(key)
		if !ok {
			return "", false
		}
		return ids.Room(self, ids.DirectSlot(agent, login)), true
	case strings.HasPrefix(key, "agent:"):
		w := strings.TrimPrefix(key, "agent:")
		if !ids.ValidSlug(w) {
			return "", false
		}
		return ids.Room(self, ids.AgentsSlot(w)), true
	case strings.HasPrefix(key, "room:"):
		n := strings.TrimPrefix(key, "room:")
		if !slices.ContainsFunc(r.cfg.Named, func(x rooms.StandingNamed) bool { return x.Name == n }) {
			return "", false
		}
		return ids.Room(self, ids.NamedSlot(n)), true
	}
	return "", false
}

// isStandingKey says whether key is the standing set's to answer: a dm:,
// agent: or room: key. One that names no room the set has gets no room.
func isStandingKey(key string) bool {
	return strings.HasPrefix(key, "dm:") || strings.HasPrefix(key, "agent:") || strings.HasPrefix(key, "room:")
}

// keyOf is the table key of a standing room; "" for a remote/ room, which
// no table key names.
func keyOf(sr rooms.StandingRoom) string {
	switch {
	case strings.HasPrefix(sr.Slot, ids.SlotDirect):
		rest := strings.TrimPrefix(sr.Slot, ids.SlotDirect)
		agent, login, ok := strings.Cut(rest, "/")
		if !ok {
			return ""
		}
		return rooms.DM(agent, login)
	case strings.HasPrefix(sr.Slot, ids.SlotAgents):
		return rooms.AgentRoom(strings.TrimPrefix(sr.Slot, ids.SlotAgents))
	case strings.HasPrefix(sr.Slot, ids.SlotNamed):
		return rooms.NamedRoom(strings.TrimPrefix(sr.Slot, ids.SlotNamed))
	}
	return ""
}

func (r *recordRooms) idParty(p rooms.Party) ids.Party {
	switch p.Kind {
	case rooms.KindAgent:
		return ids.Party{Kind: ids.KindAgent, Instance: r.cfg.Self, Name: p.Name}
	case rooms.KindUser:
		return ids.Party{Kind: ids.KindUser, Instance: r.cfg.Self, Name: strings.ToLower(p.Name)}
	}
	return ids.Party{Kind: string(p.Kind), Instance: r.cfg.Self, Name: p.Name}
}

func (r *recordRooms) localParty(p ids.Party) (rooms.Party, bool) {
	if p.Instance != r.cfg.Self {
		return rooms.Party{}, false
	}
	switch p.Kind {
	case ids.KindAgent:
		return rooms.Agent(p.Name), true
	case ids.KindUser:
		return rooms.User(p.Name), true
	}
	return rooms.Party{}, false
}

// standingRoom is the standing room of key now.
func (r *recordRooms) standingRoom(key string) (rooms.StandingRoom, bool) {
	id, ok := r.standingID(key)
	if !ok {
		return rooms.StandingRoom{}, false
	}
	s := r.set()
	if s == nil {
		return rooms.StandingRoom{}, false
	}
	return s.Room(id)
}

// The room questions.

func (r *recordRooms) May(p rooms.Party, act rooms.Action, room string) bool {
	switch {
	case isPageKey(room):
		return r.pageMay(p, act, room)
	case isRetiredKey(room):
		return r.retiredMay(p, act, room)
	case !isStandingKey(room):
		return r.table.May(p, act, room)
	}
	id, ok := r.standingID(room)
	s := r.set()
	return ok && s != nil && s.May(r.idParty(p), act, id)
}

func (r *recordRooms) Members(room string) ([]rooms.Party, bool) {
	switch {
	case isPageKey(room):
		return r.pageMembers(room)
	case isRetiredKey(room):
		return r.retiredMembers(room)
	case !isStandingKey(room):
		return r.table.Members(room)
	}
	sr, ok := r.standingRoom(room)
	if !ok {
		return nil, false
	}
	out := make([]rooms.Party, 0, len(sr.Members))
	for _, m := range sr.Members {
		if p, ok := r.localParty(m); ok {
			out = append(out, p)
		}
	}
	return out, true
}

// standingKeys is the table keys of the standing rooms, in Standing's
// order, of those keep says yes to.
func (r *recordRooms) standingKeys(keep func(rooms.StandingRoom) bool) []string {
	s := r.set()
	if s == nil {
		return nil
	}
	var out []string
	for _, sr := range s.Rooms() {
		if k := keyOf(sr); k != "" && keep(sr) {
			out = append(out, k)
		}
	}
	return out
}

// tableOnly is the keys the table answers for: hub rooms (the table has
// no room book here).
func tableOnly(keys []string) []string {
	return slices.DeleteFunc(keys, func(k string) bool { return isStandingKey(k) || isPageKey(k) })
}

// AllRooms is the standing rooms, then the rooms made on the page (by cut,
// then id), then the retired standing rooms operators still read (by id).
func (r *recordRooms) AllRooms() []string {
	out := r.standingKeys(func(rooms.StandingRoom) bool { return true })
	out = append(out, r.pageKeys()...)
	out = append(out, r.retiredKeys()...)
	return append(out, tableOnly(r.table.AllRooms())...)
}

// Rooms is the rooms p is a member of: a retired room has no member that
// posts, so it is none of them.
func (r *recordRooms) Rooms(p rooms.Party) []string {
	ip := r.idParty(p)
	out := r.standingKeys(func(sr rooms.StandingRoom) bool { return slices.Contains(sr.Members, ip) })
	for _, k := range r.pageKeys() {
		if r.pageMember(k, p) {
			out = append(out, k)
		}
	}
	return append(out, tableOnly(r.table.Rooms(p))...)
}

func (r *recordRooms) HoldsContact(room string) bool {
	switch {
	case isPageKey(room):
		m, _ := r.pageMembers(room)
		return slices.ContainsFunc(m, func(p rooms.Party) bool {
			return p.Kind == rooms.KindUser && r.table.Tier(p.Name) == rooms.TierContact
		})
	case isRetiredKey(room):
		return false
	case !isStandingKey(room):
		return r.table.HoldsContact(room)
	}
	sr, ok := r.standingRoom(room)
	return ok && sr.Contact
}

// Between is the table's rule (roomsiface.go) over the standing rooms and
// then the rooms made on the page (in AllRooms' order), with the same
// contact rules.
func (r *recordRooms) Between(a, b rooms.Party) (string, error) {
	a, b = normLocal(a), normLocal(b)
	if a == b {
		return "", rooms.ErrNoRoom
	}
	both := func(k string) bool { return r.May(a, rooms.Post, k) && r.May(b, rooms.Post, k) }
	switch {
	case a.Kind == rooms.KindAgent && b.Kind == rooms.KindUser:
		if k := rooms.DM(a.Name, b.Name); both(k) {
			return k, nil
		}
		return "", rooms.ErrNoRoom
	case a.Kind == rooms.KindUser && b.Kind == rooms.KindAgent:
		return r.Between(b, a)
	case a.Kind != rooms.KindAgent || b.Kind != rooms.KindAgent:
		return "", rooms.ErrNoRoom
	}
	cands := []string{rooms.AgentRoom(a.Name), rooms.AgentRoom(b.Name)}
	for _, n := range r.cfg.Named {
		cands = append(cands, rooms.NamedRoom(n.Name))
	}
	cands = append(cands, r.pageKeys()...)
	var withPeople []string
	contactOnly := false
	for _, k := range cands {
		if !both(k) {
			continue
		}
		m, _ := r.Members(k)
		switch {
		case slices.ContainsFunc(m, func(p rooms.Party) bool {
			return p.Kind == rooms.KindUser && r.table.Tier(p.Name) == rooms.TierContact
		}):
			contactOnly = true
		case slices.ContainsFunc(m, func(p rooms.Party) bool { return p.Kind == rooms.KindUser }):
			withPeople = append(withPeople, k)
		default:
			return k, nil
		}
	}
	switch {
	case len(withPeople) > 0:
		return withPeople[0], nil
	case contactOnly:
		return "", rooms.ErrContactOnly
	}
	return "", rooms.ErrNoRoom
}

func normLocal(p rooms.Party) rooms.Party {
	if p.Kind == rooms.KindUser {
		p.Name = strings.ToLower(p.Name)
	}
	return p
}

// Peers is every party of a room p could share by Between, sorted: only a
// member of some room can be one.
func (r *recordRooms) Peers(p rooms.Party) []rooms.Party {
	p = normLocal(p)
	seen := map[rooms.Party]bool{}
	var out []rooms.Party
	for _, k := range r.AllRooms() {
		m, _ := r.Members(k)
		for _, q := range m {
			q = normLocal(q)
			if q == p || seen[q] {
				continue
			}
			seen[q] = true
			if _, err := r.Between(p, q); err == nil {
				out = append(out, q)
			}
		}
	}
	slices.SortFunc(out, func(x, y rooms.Party) int { return cmp.Compare(x.String(), y.String()) })
	return out
}

func (r *recordRooms) Address(sender rooms.Party, room string, names []string, first string) (rooms.Addressing, bool) {
	if !isStandingKey(room) && !isPageKey(room) {
		return r.table.Address(sender, room, names, first)
	}
	if !r.May(sender, rooms.Post, room) {
		return rooms.Addressing{}, false
	}
	members, _ := r.Members(room)
	return rooms.AddressIn(sender, members, r.table.Handle, names, first), true
}

func (r *recordRooms) Pin(instance string) (string, bool) { return r.table.Pin(instance) }
func (r *recordRooms) SharedRooms() []string              { return r.table.SharedRooms() }
func (r *recordRooms) SharedID(key string) (string, bool) { return r.table.SharedID(key) }
func (r *recordRooms) SharedKey(id string) string         { return r.table.SharedKey(id) }
func (r *recordRooms) SharedSource(key string) string     { return r.table.SharedSource(key) }
func (r *recordRooms) Tier(login string) string           { return r.table.Tier(login) }
func (r *recordRooms) Handle(p rooms.Party) string        { return r.table.Handle(p) }
func (r *recordRooms) SharedOperatorPin(id, instance, login string) (string, bool) {
	return r.table.SharedOperatorPin(id, instance, login)
}

// The records.

// write is the identity, trust and time of a record write.
func (r *recordRooms) write(srv serverRec) ownWrite {
	return ownWrite{Me: r.b.chatID, Trust: r.trust, Server: srv, Now: r.b.now(),
		IsContact: func(l string) bool { return r.table.Tier(l) == rooms.TierContact }}
}

// recordCallTimeout bounds one record call to the chat server.
const recordCallTimeout = 10 * time.Second

// serverRecOf asks the server for its record of id: unknown on any error
// but its 404 (no record).
func (r *recordRooms) serverRecOf(ctx context.Context, id string) serverRec {
	ctx, cancel := context.WithTimeout(ctx, recordCallTimeout)
	defer cancel()
	raw, err := r.srv.Record(ctx, id)
	var ce *chatclient.Error
	switch {
	case errors.As(err, &ce) && ce.Status == http.StatusNotFound:
		return serverRec{Known: true}
	case err != nil:
		return serverRec{}
	}
	rec, err := identity.ParseRecord(raw)
	if err != nil {
		return serverRec{}
	}
	return serverRec{Known: true, Rev: rec.Rev, Digest: rec.DigestHex()}
}

// record is the verified local record of the own room id; nil when there
// is none.
func (r *recordRooms) record(id string) (*identity.Record, error) {
	r.mu.Lock()
	if rec, ok := r.cache[id]; ok {
		r.mu.Unlock()
		return rec, nil
	}
	epoch := r.epoch
	r.mu.Unlock()
	rec, err := r.rs.records.ownRecord(r.trust, id)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	if r.epoch == epoch {
		// No write or forget ran meanwhile: what was read is current.
		r.cache[id] = rec
	}
	r.mu.Unlock()
	return rec, nil
}

// wrote puts a record just signed or read in the cache, unless the cache
// holds a higher rev of the id: a repair that read rev N races a write of
// N+1, and the cache must never go back to N (S2).
func (r *recordRooms) wrote(rec *identity.Record) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.epoch++
	if have := r.cache[rec.ID]; have != nil && have.Rev > rec.Rev {
		return
	}
	r.cache[rec.ID] = rec
	if rec.Deleted {
		delete(r.own, rec.ID)
		r.tombs[rec.ID] = rec.Time
	} else {
		r.own[rec.ID] = ownInfo{name: rec.Name, cut: rec.Cut}
		delete(r.tombs, rec.ID)
	}
}

// forget drops id from the cache, after a write that may have failed half
// way, or a put the server refused.
func (r *recordRooms) forget(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.epoch++
	delete(r.cache, id)
}

// serverHas notes what the server holds of id. A listed or fetched answer
// (exact) replaces what was known; a put that succeeded only raises it, so
// a put of an older rev that raced a newer one cannot lower it. A lower
// value than the truth only costs a put of the same record again.
func (r *recordRooms) serverHas(id string, srv serverRec, exact bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if have, ok := r.synced[id]; ok && !exact && have.Rev >= srv.Rev {
		return
	}
	r.synced[id] = srv
}

// serverUnknown forgets what the server holds of id: the next write or post
// there asks it again.
func (r *recordRooms) serverUnknown(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.synced, id)
}

// serverOf is what the server holds of id as this run knows it; Known
// false when it does not.
func (r *recordRooms) serverOf(id string) serverRec {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.synced[id]
}

// aheadOf is the *serverAheadError of a server record newer than rec, or
// another one at its rev; nil otherwise.
func aheadOf(srv serverRec, rec *identity.Record) error {
	if srv.Known && (srv.Rev > rec.Rev || srv.Rev == rec.Rev && srv.Digest != "" && srv.Digest != rec.DigestHex()) {
		return &serverAheadError{ID: rec.ID, Local: rec.Rev, Server: srv.Rev}
	}
	return nil
}

// aheadFailure is the room's *serverAheadError when the last pass or post
// found the server ahead of the local file, else nil. Only the operator's
// choice (lever identity records, W9) signs above it.
func (r *recordRooms) aheadFailure(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	var ahead *serverAheadError
	if err := r.failed[id]; errors.As(err, &ahead) {
		return ahead
	}
	return nil
}

// put sends the signed record to the server. A refusal by a newer or other
// record there (409) is a restored state directory: the operator's choice
// (lever identity records), never this broker's.
func (r *recordRooms) put(ctx context.Context, raw []byte) error {
	ctx, cancel := context.WithTimeout(ctx, recordCallTimeout)
	defer cancel()
	_, err := r.srv.PutRecord(ctx, raw)
	return err
}

// ensure is called just before a row that is not a system row is posted in
// the standing room key: the room's record is written when it has none
// (lazy), brought in line with config when its members changed, and put on
// the server when the server lacks it. Any failure refuses the post: no
// row goes into a room whose record does not hold its sender. A server
// that is ahead of the local file refuses with a *serverAheadError
// (errServerAhead), and nothing is signed above it.
func (r *recordRooms) ensure(ctx context.Context, key string) error {
	if isPageKey(key) {
		return r.ensurePage(ctx, key)
	}
	id, ok := r.standingID(key)
	if !ok {
		return fmt.Errorf("chat records: %s is not a standing room", key)
	}
	if r.set() == nil {
		return errors.New("chat records: no standing rooms")
	}
	if err := r.aheadFailure(id); err != nil {
		return err
	}
	srv := r.serverOf(id)
	if !srv.Known {
		// Not known since the start (or since a put failed): ask, so a
		// write is checked against it and a record it lacks is put.
		if srv = r.serverRecOf(ctx, id); !srv.Known {
			return fmt.Errorf("%w: %s", errServerUnknown, id)
		}
		r.serverHas(id, srv, true)
	}
	rec, _, what, dropped, err := r.rs.syncRecord(r.write(srv), id)
	if err != nil {
		r.forget(id)
		r.fail(id, err)
		return err
	}
	if what == "" {
		// Nothing written: signOwn did not compare it with the server.
		if err := aheadOf(srv, rec); err != nil {
			r.fail(id, err)
			return err
		}
	} else {
		r.audit(what, id, dropped)
	}
	r.wrote(rec)
	if srv.Rev >= rec.Rev {
		r.ok(id)
		return nil
	}
	_, err = r.syncOwn(ctx, id, srv)
	return err
}

func (r *recordRooms) fail(id string, err error) {
	r.mu.Lock()
	r.failed[id] = err
	r.mu.Unlock()
	r.b.audit("rooms", "broker", "error", "chat records: "+id+": "+err.Error())
}

func (r *recordRooms) ok(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.failed, id)
}

// audit is one record change of a reconcile or a lazy write, with the
// spans dropped to keep the record in its bounds: their rows are hidden
// from then on.
func (r *recordRooms) audit(what, id string, dropped []string) {
	r.b.audit("rooms", "broker", "allow", "chat records: "+what+" "+id, "dropped", len(dropped))
	for _, d := range dropped {
		r.b.audit("rooms", "broker", "allow", "chat records: "+id+": dropped "+d+" (its rows are hidden from now on)")
	}
}

// systemOK reports whether a system line may go into the standing room
// key now: only where a live record exists that allows one (4.3); it never
// makes a record.
func (r *recordRooms) systemOK(key string) bool {
	id, ok := r.keyID(key)
	if !ok {
		return false
	}
	rec, err := r.record(id)
	return err == nil && rec != nil && !rec.Deleted && rec.SystemRowAllowed(r.cfg.Self, signedNow(r.b.now()))
}

// accept checks one row of the standing room id against its record
// (verifyMessage) and returns it in its local form, and whether an agent
// may see it (class current, not imported). A room with no record has no
// row.
func (r *recordRooms) accept(id string, m msgstore.Message) (msgstore.Message, bool, bool) {
	rec, err := r.record(id)
	if err != nil || rec == nil {
		return msgstore.Message{}, false, false
	}
	v := verifyMessage(rec, r.trust, m, r.b.now())
	if !v.shown() {
		return msgstore.Message{}, false, false
	}
	out := m
	out.Tier = v.Tier // the signed tier of an own current row; else none (1.4, B6)
	out.From, out.To, out.States = "", nil, map[string]string{}
	if v.System {
		out.From = partySystem
	} else if p, ok := r.localParty(v.From); ok {
		out.From = p.String()
	} else {
		return msgstore.Message{}, false, false
	}
	for _, t := range m.To {
		p, ok := ids.ParseParty(t)
		lp, local := r.localParty(p)
		if !ok || !local {
			return msgstore.Message{}, false, false
		}
		out.To = append(out.To, lp.String())
	}
	// The states are the server's own records and decide nothing: only
	// this instance's agents, in a known state, at most MaxParties.
	for party, st := range m.States {
		p, ok := ids.ParseParty(party)
		if !ok || p.Kind != ids.KindAgent || !msgstore.ValidState(st) || len(out.States) >= msgstore.MaxParties {
			continue
		}
		if lp, local := r.localParty(p); local {
			out.States[lp.String()] = st
		}
	}
	return out, v.forAgents(), true
}

// joined is the read bound of p in the own room key: an agent or a
// contact reads only from the start of its open span in the room's record
// (a member added again, or a name used again, reads nothing of before);
// an operator reads the whole room. A member with no open span reads
// nothing (the bound is now) until the record holds it.
func (r *recordRooms) joined(key string, p rooms.Party) (time.Time, bool) {
	if p.Kind == rooms.KindUser && r.table.Tier(p.Name) != rooms.TierContact {
		return time.Time{}, false
	}
	id, ok := r.keyID(key)
	if !ok {
		return r.b.now(), true
	}
	rec, err := r.record(id)
	if err != nil {
		return r.b.now(), true
	}
	if rec == nil {
		return time.Time{}, false // no record, no row
	}
	for _, sp := range rec.PartySpans(r.idParty(p)) {
		if sp.Open() {
			return sp.Since, true
		}
	}
	return r.b.now(), true
}

// noRecord reports whether id is a room on records (onRecords) that has
// no record here, so no row: its reads are answered without the server.
func (r *recordRooms) noRecord(id string) bool {
	if !r.onRecords(id) {
		return false
	}
	rec, err := r.record(id)
	return err == nil && rec == nil
}

// onRecords reports whether the rows of id are checked against a local
// record: every id this instance owns, standing or made on the page. It
// goes by the id alone, never by the standing set now, so a room that left
// the set (a destroy, a seal, a lost reach) between a reader's May and the
// check is still checked against its record, and an id with no record (or
// a file that does not read) has no row.
func (r *recordRooms) onRecords(id string) bool {
	owner, ok := ids.RoomOwner(id)
	return ok && owner == r.cfg.Self
}

// recordJoins is the join bound with the standing rooms on records: the
// record's spans for a standing key, the old bound for any other.
type recordJoins struct {
	r     *recordRooms
	other roomJoins
}

func (j recordJoins) joined(room string, p rooms.Party) (time.Time, bool) {
	if isOwnKey(room) {
		return j.r.joined(room, p)
	}
	return j.other.joined(room, p)
}
