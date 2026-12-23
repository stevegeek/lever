package broker

// Standing rooms on room records. The
// rooms config wants (rooms.Standing over config and the registry) are real
// rooms on the chat server: each has an owner-signed record, written by
// this broker at the room's first row that is not a system row (lazy) and
// brought in line with config by a reconcile at start and after every
// change of the registry; its rows are signed by this broker and read back
// through verifyMessage against that record.
//
// recordRooms answers every room question (roomsiface.go). The standing
// questions (dm:, agent: and configured room: keys) come from the standing
// set, rebuilt whenever the registry changed (agentRegistry.gen), so a
// seal, a destroy or a lost reach takes effect at the next question.
// roomID maps a standing key to its id, ids.Room(self, slot). Rooms made on the page
// are records too (roomspage.go): keys "page:<hex>" of the ids
// ids.Room(self, ids.PageSlot(random)), and a retired standing room, which
// operators still read, is listed as "rec:<hex>". The remote/ rooms of the
// joins are standing rooms with keys
// "remote:<agent>/<instance>", and the rooms of other owners this
// instance joined or is shown (roomsjoin.go) have keys "hub:<id>". The
// config policy (Tier, Handle, Pin) is rooms.Policy's, and a key of no
// kind above is no room. Every room is on records, on the local chat
// server or a central one, and the chat server requires them. A hub (its
// own chat server or another's) has no standing rooms, only rooms made on
// its page, with member instances it pins.
//
// Where the rest lives:
//
//  1. SpanOpen, the skew guard and the pin rules for rows of other
//     instances are the feed's (roomsfeed.go); the member side of rooms
//     another instance makes is roomsjoin.go.
//  2. remote/ rooms and the 24 hour re-sign (roomsrecon.go, resign).
//  3. lever identity records (recverbs.go, cli/host/identity_records.go);
//     doctor's rows over FailedRooms, RoomsOff and JoinedRooms read the
//     dropped route.
//  4. Upgrade: the refusal of an earlier pre-release's chat state, and
//     the 1.x importer's records (recimport.go).
//  5. A key rotation needs the identity lock, which the broker's process
//     holds for its whole life (brokerctl.startChat), so it never runs
//     under a running broker: the trust built at start holds, and only a
//     fingerprint pin's resolution adds to it (pins.go).

import (
	"bytes"
	"cmp"
	"context"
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
	"github.com/stevegeek/lever/internal/sentledger"
)

// errNotPut is a record written here that the chat server did not take
// (yet): the repair puts it again.
var errNotPut = errors.New("the record was not put on the chat server")

// recordRooms is the broker's rooms with the standing rooms on records.
type recordRooms struct {
	b *Broker
	// policy is config's policy (Tier, Handle, Pin).
	policy *rooms.Policy
	cfg    rooms.StandingConfig
	// hub is a hub on its own chat server: no standing rooms, only rooms
	// made on its page.
	hub bool
	rs  *roomSet
	srv RecordServer
	// pins is the reader's trust: the own key, retired keys, the pins of
	// other instances (fingerprint pins resolved as they are seen,
	// pins.go) and pin history.
	pins *pinSet
	// wake is signalled when a fingerprint pin resolves or an own tombstone
	// is removed: the records loop reconciles then (runRecords).
	wake chan struct{}
	// joins is chat.instances[].join by pinned instance.
	joins map[string]JoinPolicy
	// joined is the rooms of other owners this instance reads, as the
	// last join pass decided them (roomsjoin.go).
	foreign atomic.Pointer[joinedSnap]
	cur     atomic.Pointer[standingSnap] // set's cache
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
	// post there asks the server first, so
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
	// bounded is the remote/ rooms of spawned agents not made, each with its
	// bound, as the last reconcile or post found them (never changed in
	// place); boundSaid those audited (setBounded).
	bounded   map[string]string
	boundSaid map[boundedRoom]bool
	// tombs is the own tombstones by id, with their times: kept by wrote
	// and rescan, counted against maxTombstonesForNew.
	tombs map[string]time.Time
	// notOrphan is the ids the server lists with no local file that were
	// found tombstones there, or records this instance did not sign, at
	// the rev listed (orphans). orphanAt is the orphans found, at the rev
	// audited: each is audited once a rev. Both keep only ids of the last
	// whole list (syncedFromList).
	notOrphan map[string]uint64
	orphanAt  map[string]uint64
	// puts is the times of the record puts of the last hour, oldest
	// first: at most recordPutsHour (put).
	puts []time.Time

	// joinMu guards the join pass's memory (roomsjoin.go): the records
	// that failed, by id, and each owner's backoff.
	joinMu     sync.Mutex
	joinFailed map[string]joinFailure
	joinWait   map[string]joinBackoff
}

var _ brokerRooms = (*recordRooms)(nil)

// trustNow is the reader's trust now (pins.go).
func (r *recordRooms) trustNow() identity.Trust { return r.pins.trust() }

// standingConfig is the standing part of a rooms config, with the
// remote/ rooms of the joins; a hub has no standing rooms.
func standingConfig(self string, c rooms.Config, joins map[string]JoinPolicy) (rooms.StandingConfig, error) {
	if c.NoManager {
		return rooms.StandingConfig{}, errors.New("rooms on records: a hub has no standing rooms")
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
		sc.Named = append(sc.Named, rooms.StandingNamed{Name: n.Name, Members: slices.Clone(n.Members), People: slices.Clone(n.People)})
	}
	for _, inst := range slices.Sorted(maps.Keys(joins)) {
		j := joins[inst]
		sc.Remote = append(sc.Remote, rooms.RemoteJoin{Instance: inst, Agents: slices.Clone(j.Agents), Operators: slices.Clone(j.Operators)})
	}
	return sc, nil
}

// checkInstance stands for this instance in CheckStandingRooms: the ids it
// makes are thrown away, so any valid instance id will do.
const checkInstance = "00000000-0000-4000-8000-000000000000"

// CheckStandingRooms reports whether the standing rooms of c, with the
// remote/ rooms of joins, can be built: what newRecordRooms refuses besides
// config's policy (rooms.Standing's bounds, such as a named
// room of more than rooms.MaxRoomParties members). brokerctl calls it at
// start, so such a config stops the start with this error instead of
// leaving the broker with no rooms. A hub has no standing rooms.
func CheckStandingRooms(c rooms.Config, joins map[string]JoinPolicy) error {
	if c.NoManager {
		return nil
	}
	sc, err := standingConfig(checkInstance, c, joins)
	if err != nil {
		return err
	}
	_, err = rooms.Standing(sc, nil)
	return err
}

// StandingRooms is the standing set of config c for the instance self,
// with no spawned agent and no remote/ room: the importer's (upgrade1x)
// answer to whether a direct room exists and a login's tier, with no rooms
// table. A hub has no standing rooms: nil.
func StandingRooms(self string, c rooms.Config) (*rooms.StandingSet, error) {
	if c.NoManager {
		return nil, nil
	}
	sc, err := standingConfig(self, c, nil)
	if err != nil {
		return nil, err
	}
	return rooms.Standing(sc, nil)
}

// newRecordRooms builds the rooms of a broker with records: the config
// policy, and the standing set over the registry. Any error
// leaves the broker with no rooms (fail closed).
func (b *Broker) newRecordRooms(c rooms.Config, cr *ChatRecords) (*recordRooms, error) {
	if b.chatID == nil || cr.Server == nil {
		return nil, errors.New("rooms on records: no identity or no record server")
	}
	// A hub (its own chat server or another's): no manager, no standing
	// room.
	hub := c.NoManager
	sc := rooms.StandingConfig{Self: b.chatID.ID(), Operators: slices.Clone(c.Operators)}
	if !hub {
		var err error
		if sc, err = standingConfig(b.chatID.ID(), c, cr.Joins); err != nil {
			return nil, err
		}
		if _, err := rooms.Standing(sc, spawnedRegistry{b}); err != nil {
			return nil, err
		}
	}
	// Rooms made on the page are records here (roomspage.go).
	t, err := rooms.NewPolicy(c)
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
		// the current key listed: it is not retired.
		if !bytes.Equal(k.Key, trust.SelfKey) {
			trust.Retired.Keys = append(trust.Retired.Keys, k)
		}
	}
	for _, p := range cr.Pins {
		if p.ID == trust.Self || !ids.ValidInstance(p.ID) {
			return nil, fmt.Errorf("rooms on records: the pin of %q is not another instance's", p.ID)
		}
	}
	for inst, fp := range cr.Fingerprints {
		if inst == trust.Self || !ids.ValidInstance(inst) || fingerprintHex(fp) == "" {
			return nil, fmt.Errorf("rooms on records: the pin of %q is not another instance's fingerprint", inst)
		}
	}
	for inst := range cr.Joins {
		if _, full := cr.Fingerprints[inst]; !full && !slices.ContainsFunc(cr.Pins, func(p identity.Pin) bool { return p.ID == inst }) {
			return nil, fmt.Errorf("rooms on records: join of %q, which is not pinned", inst)
		}
	}
	pins := newPinSet(trust, cr.Pins, cr.Fingerprints, cr.PinNames, cr.SavePins, b.now)
	wake := make(chan struct{}, 1)
	pins.note = func(inst, fp string) {
		b.audit("rooms", "broker", "allow", "chat pins: the key of instance "+inst+" matches its pinned fingerprint; pinned", "fingerprint", fp)
		// The records that name it (its remote/ rooms, a key that rotated)
		// are written at once, not at the next retry.
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	pins.warn = func(line string) { b.audit("rooms", "broker", "error", line) }
	if pins.startErr != nil {
		b.audit("rooms", "broker", "error", "chat pins: "+identity.PinsFile+" not written at the start: "+pins.startErr.Error())
	}
	r := &recordRooms{b: b, policy: t, cfg: sc, hub: hub, rs: newRoomSet(nil, recs), srv: cr.Server, pins: pins, wake: wake,
		joins: maps.Clone(cr.Joins), own: map[string]ownInfo{},
		cache: map[string]*identity.Record{}, synced: map[string]serverRec{}, failed: map[string]error{},
		putLocks: map[string]*sync.Mutex{}, tombs: map[string]time.Time{}, notOrphan: map[string]uint64{}, orphanAt: map[string]uint64{}}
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
		agent, login, ok := rooms.ParseDirectKey(key)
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
	case strings.HasPrefix(key, keyRemote):
		agent, inst, ok := strings.Cut(strings.TrimPrefix(key, keyRemote), "/")
		if !ok || !ids.ValidSlug(agent) || !ids.ValidInstance(inst) {
			return "", false
		}
		return ids.Room(self, ids.RemoteSlot(agent, inst)), true
	}
	return "", false
}

// keyRemote starts the key of a remote/ room: "remote:" and
// "<agent>/<instance>", the slot's own words.
const keyRemote = "remote:"

// remoteOf is the agent and the pinned instance of the own remote/ room
// id; false for any other id.
func (r *recordRooms) remoteOf(id string) (agent, inst string, ok bool) {
	s := r.set()
	if s == nil {
		return "", "", false
	}
	sr, ok := s.Room(id)
	if !ok {
		return "", "", false
	}
	rest, ok := strings.CutPrefix(sr.Slot, ids.SlotRemote)
	if !ok {
		return "", "", false
	}
	return strings.Cut(rest, "/")
}

// isStandingKey says whether key is the standing set's to answer: a dm:,
// agent:, room: or remote: key. One that names no room the set has gets no
// room.
func isStandingKey(key string) bool {
	return strings.HasPrefix(key, "dm:") || strings.HasPrefix(key, "agent:") || strings.HasPrefix(key, "room:") ||
		strings.HasPrefix(key, keyRemote)
}

// keyOf is the key of a standing room.
func keyOf(sr rooms.StandingRoom) string {
	switch {
	case strings.HasPrefix(sr.Slot, ids.SlotDirect):
		rest := strings.TrimPrefix(sr.Slot, ids.SlotDirect)
		agent, login, ok := strings.Cut(rest, "/")
		if !ok {
			return ""
		}
		return rooms.DirectKey(agent, login)
	case strings.HasPrefix(sr.Slot, ids.SlotAgents):
		return rooms.AgentsKey(strings.TrimPrefix(sr.Slot, ids.SlotAgents))
	case strings.HasPrefix(sr.Slot, ids.SlotNamed):
		return rooms.NamedKey(strings.TrimPrefix(sr.Slot, ids.SlotNamed))
	case strings.HasPrefix(sr.Slot, ids.SlotRemote):
		return keyRemote + strings.TrimPrefix(sr.Slot, ids.SlotRemote)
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
	case isJoinedKey(room):
		return r.joinedMay(p, act, room)
	case !isStandingKey(room):
		return false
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
	case isJoinedKey(room):
		jr := r.joinedRoomOf(room)
		if jr == nil {
			return nil, false
		}
		return jr.members(), true
	case !isStandingKey(room):
		return nil, false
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

// AllRooms is the standing rooms, then the rooms made on the page (by cut,
// then id), then the retired standing rooms operators still read (by id),
// then the rooms of other owners this instance's agents or people are in
// (by id). An operator of this instance reads only those of another
// owner's rooms that list it.
func (r *recordRooms) AllRooms() []string {
	out := r.standingKeys(func(rooms.StandingRoom) bool { return true })
	out = append(out, r.pageKeys()...)
	out = append(out, r.retiredKeys()...)
	return append(out, r.joinedKeys(func(*joinedRoom) bool { return true })...)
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
	lp := normLocal(p)
	return append(out, r.joinedKeys(func(jr *joinedRoom) bool { return slices.Contains(jr.members(), lp) })...)
}

func (r *recordRooms) HoldsContact(room string) bool {
	switch {
	case isPageKey(room):
		m, _ := r.pageMembers(room)
		return slices.ContainsFunc(m, func(p rooms.Party) bool {
			return p.Kind == rooms.KindUser && r.policy.Tier(p.Name) == rooms.TierContact
		})
	case isRetiredKey(room), isJoinedKey(room):
		return false // a room of another owner never lists a contact (joinRule)
	case !isStandingKey(room):
		return false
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
		if k := rooms.DirectKey(a.Name, b.Name); both(k) {
			return k, nil
		}
		return "", rooms.ErrNoRoom
	case a.Kind == rooms.KindUser && b.Kind == rooms.KindAgent:
		return r.Between(b, a)
	case a.Kind != rooms.KindAgent || b.Kind != rooms.KindAgent:
		return "", rooms.ErrNoRoom
	}
	cands := []string{rooms.AgentsKey(a.Name), rooms.AgentsKey(b.Name)}
	for _, n := range r.cfg.Named {
		cands = append(cands, rooms.NamedKey(n.Name))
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
			return p.Kind == rooms.KindUser && r.policy.Tier(p.Name) == rooms.TierContact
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
	if !isStandingKey(room) && !isPageKey(room) && !isJoinedKey(room) {
		return rooms.Addressing{}, false
	}
	if !r.May(sender, rooms.Post, room) {
		return rooms.Addressing{}, false
	}
	members, _ := r.Members(room)
	return rooms.AddressIn(sender, members, r.policy.Handle, names, first), true
}

func (r *recordRooms) Pin(instance string) (string, bool) { return r.policy.Pin(instance) }
func (r *recordRooms) Tier(login string) string           { return r.policy.Tier(login) }
func (r *recordRooms) Handle(p rooms.Party) string        { return r.policy.Handle(p) }

// The records.

// write is the identity, trust and time of a record write.
func (r *recordRooms) write(srv serverRec) ownWrite {
	return ownWrite{Me: r.b.chatID, Trust: r.trustNow(), Server: srv, Now: r.b.now(),
		IsContact: func(l string) bool { return r.policy.Tier(l) == rooms.TierContact }}
}

// recordCallTimeout bounds one record call to the chat server.
const recordCallTimeout = 10 * time.Second

// serverRecOf asks the server for its record of id: unknown on any error
// but its 404 (no record), and Signed when this instance signed it.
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
	return ownSigned(r.trustNow(), id, raw)
}

// record is the verified local record of the own room id, or the record
// of a room of another owner as the last join pass kept it while it is
// fresh; nil when there is none.
func (r *recordRooms) record(id string) (*identity.Record, error) {
	if owner, ok := ids.RoomOwner(id); !ok || owner != r.cfg.Self {
		return r.joinedRecord(id), nil
	}
	r.mu.Lock()
	if rec, ok := r.cache[id]; ok {
		r.mu.Unlock()
		return rec, nil
	}
	epoch := r.epoch
	r.mu.Unlock()
	rec, err := r.rs.records.ownRecord(r.trustNow(), id)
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
// N+1, and the cache must never go back to N.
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

// syncedFromList takes a whole list of the server's records of this
// instance: what is known of the server becomes the list's word for the
// ids this instance has a reason to know (a standing room now, a live own
// record, a tombstone), and nothing for any other id. A hostile server
// that lists ids by the thousand so grows no map of this run.
func (r *recordRooms) syncedFromList(list map[string]serverRec) {
	keep := map[string]bool{}
	if s := r.set(); s != nil {
		for _, sr := range s.Rooms() {
			keep[sr.ID] = true
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for id := range r.own {
		keep[id] = true
	}
	for id := range r.tombs {
		keep[id] = true
	}
	synced := make(map[string]serverRec, len(keep))
	for id := range keep {
		if srv, ok := list[id]; ok {
			synced[id] = srv
		} else {
			synced[id] = serverRec{Known: true} // the list is whole: the server holds none
		}
	}
	r.synced = synced
	for _, m := range []map[string]uint64{r.notOrphan, r.orphanAt} {
		for id := range m {
			if _, ok := list[id]; !ok {
				delete(m, id)
			}
		}
	}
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
// choice (lever identity records) signs above it.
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
//
// Every put counts against the chat server's record writes of the hour
// (chatserver.MaxRecordWrites), as this run counts them: a put of the
// records loop (backgroundPuts) waits once recordPutsBackground are used,
// so posts and the page keep the rest; no put is tried once the server's
// bound is used. Both answers are errRecordBudget.
func (r *recordRooms) put(ctx context.Context, raw []byte) error {
	now := r.b.now()
	r.mu.Lock()
	n := r.putsInHour(now)
	switch {
	case n >= recordPutsHour:
		r.mu.Unlock()
		return fmt.Errorf("%w: %d of the chat server's %d this hour", errRecordBudget, n, recordPutsHour)
	case n >= recordPutsBackground && ctx.Value(backgroundPutsKey{}) != nil:
		r.mu.Unlock()
		return fmt.Errorf("%w: %d of the chat server's %d this hour; the rest is kept for posts", errRecordBudget, n, recordPutsHour)
	}
	r.puts = append(r.puts, now)
	r.mu.Unlock()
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
//
// A put that did not happen (errNotPut: the record writes of the hour are
// used, or the server is busy) does not refuse the post when the server
// holds a record of the room, signed here and not newer than the local
// one, in which sender has an open span: the server takes the row on it,
// and this instance reads the row on its local record. The change the
// server lacks then only adds or closes other spans; the records loop
// puts it.
func (r *recordRooms) ensure(ctx context.Context, key string, sender rooms.Party) error {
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
	rec, _, what, dropped, err := r.rs.syncRecord(r.write(srv), id, r.wrote)
	var bound *remoteBoundError
	if errors.As(err, &bound) {
		r.setBounded(map[string]string{bound.ID: bound.Bound}, false)
		return err // no failure of the room: a reconcile makes it later
	}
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
	if srv.Rev >= rec.Rev {
		r.ok(id)
		return nil
	}
	if _, err = r.syncOwn(ctx, id, srv); errors.Is(err, errNotPut) && r.serverHolds(ctx, rec, sender) {
		return nil
	}
	return err
}

// serverHolds reports whether the server's record of rec's room is one
// this instance signed for that id, live, at a rev not above rec's, with
// sender's span open in it.
func (r *recordRooms) serverHolds(ctx context.Context, rec *identity.Record, sender rooms.Party) bool {
	ctx, cancel := context.WithTimeout(ctx, recordCallTimeout)
	defer cancel()
	raw, err := r.srv.Record(ctx, rec.ID)
	if err != nil || !ownSigned(r.trustNow(), rec.ID, raw).Signed {
		return false
	}
	held, err := identity.ParseRecord(raw)
	return err == nil && !held.Deleted && held.Rev <= rec.Rev && held.PartyOpen(r.idParty(sender))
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

// setBounded takes the remote/ rooms found past a bound: all of them (a
// reconcile), or one more (a post). Each is audited once per bound until a
// reconcile finds it past none.
func (r *recordRooms) setBounded(now map[string]string, all bool) {
	var lines []string
	r.mu.Lock()
	next, said := map[string]string{}, map[boundedRoom]bool{}
	if !all {
		maps.Copy(next, r.bounded)
	}
	maps.Copy(next, now)
	for k := range r.boundSaid {
		if next[k.id] != "" {
			said[k] = true
		}
	}
	for _, id := range slices.Sorted(maps.Keys(next)) {
		if k := (boundedRoom{id, next[id]}); !said[k] {
			said[k] = true
			lines = append(lines, (&remoteBoundError{ID: id, Bound: next[id]}).Error())
		}
	}
	r.bounded, r.boundSaid = next, said
	r.mu.Unlock()
	for _, l := range lines {
		r.b.audit("rooms", "broker", "deny", l)
	}
}

// boundedRoom is a remote/ room not made and the bound that held it back.
type boundedRoom struct{ id, bound string }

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

// Local marks of a row of another instance in its local form: the class
// of its sender key, kept in Tier, which such a row never
// carries otherwise (1.4: the signed tier of another instance is
// ignored). The page marks an unverified row "sender not pinned here".
const (
	tierUnverified = "unverified"
	tierPast       = "past"
)

// accept checks one row of the room id (own, or of another owner) against
// its record (verifyMessage) and returns it in its local form, and whether
// an agent may see it as a row of the room (class current, of this
// instance, not imported). A room with no record has no row.
//
// A row of another instance is shown to people only here: its sender is
// "remote:<instance>/<agent>" or the person's remote kind (as this
// instance's operator only when countsAsOperator says so), its class is in
// Tier (tierUnverified, tierPast; "" when current), and its addressees are
// this instance's own; an agent of another instance among them is
// "remote:<instance>/<agent>", and a person of one its remote person kind
// (never as an operator), for foreignTo to name. An agent learns of it only from the feed, which
// records each delivery in the sent ledger.
func (r *recordRooms) accept(id string, m msgstore.Message) (msgstore.Message, bool, bool) {
	rec, err := r.record(id)
	if err != nil || rec == nil {
		return msgstore.Message{}, false, false
	}
	v := verifyMessage(rec, r.trustNow(), m, r.b.now())
	if !v.shown() {
		return msgstore.Message{}, false, false
	}
	out := m
	out.Tier = v.Tier // the signed tier of an own current row; else none
	out.From, out.To, out.States = "", nil, map[string]string{}
	forAgents := v.forAgents()
	switch p, local := r.localParty(v.From); {
	case v.System:
		out.From = partySystem
	case local:
		out.From = p.String()
	case v.From.Kind == ids.KindAgent:
		out.From, forAgents = sentledger.RemoteKind(v.From.Instance, v.From.Name), false
	case v.From.Kind == ids.KindUser:
		op := v.Class == identity.ClassCurrent && v.SpanOpen && r.countsAsOperator(rec, v.From.Instance, v.From.Name)
		out.From, forAgents = sentledger.RemotePersonKind(v.From.Instance, v.From.Name, op), false
		if out.From == "" {
			return msgstore.Message{}, false, false
		}
	default:
		return msgstore.Message{}, false, false
	}
	if v.From.Instance != r.cfg.Self && !v.System {
		switch v.Class {
		case identity.ClassUnverified:
			out.Tier = tierUnverified
		case identity.ClassPast:
			out.Tier = tierPast
		}
	}
	for _, t := range m.To {
		p, ok := ids.ParseParty(t)
		if !ok {
			return msgstore.Message{}, false, false
		}
		if lp, local := r.localParty(p); local {
			out.To = append(out.To, lp.String())
		} else if p.Kind == ids.KindAgent {
			out.To = append(out.To, sentledger.RemoteKind(p.Instance, p.Name))
		} else if k := sentledger.RemotePersonKind(p.Instance, p.Name, false); p.Kind == ids.KindUser && k != "" {
			out.To = append(out.To, k)
		}
	}
	// The states are the server's own records and decide nothing: agents
	// only, in a known state, at most MaxParties.
	for party, st := range m.States {
		p, ok := ids.ParseParty(party)
		if !ok || p.Kind != ids.KindAgent || !msgstore.ValidState(st) || len(out.States) >= msgstore.MaxParties {
			continue
		}
		if lp, local := r.localParty(p); local {
			out.States[lp.String()] = st
		} else {
			out.States[sentledger.RemoteKind(p.Instance, p.Name)] = st
		}
	}
	return out, forAgents, true
}

// countsAsOperator reports whether login of instance inst counts as this
// instance's operator in the room of rec: inst's pin has a
// join that lists login, and the room is one inst owns that this
// instance's agents joined, or this instance's remote/ room with inst. The
// caller has the row's class current and its span open.
func (r *recordRooms) countsAsOperator(rec *identity.Record, inst, login string) bool {
	j, ok := r.joins[inst]
	if !ok || !slices.Contains(j.Operators, strings.ToLower(login)) {
		return false
	}
	owner := rec.Owner()
	switch {
	case owner == inst:
		jr := r.joinedRoomOf(joinedKey(rec.ID))
		return jr != nil && len(jr.agents) > 0
	case owner == r.cfg.Self:
		_, with, ok := r.remoteOf(rec.ID)
		return ok && with == inst
	}
	return false
}

// joined is the read bound of p in the own room key: an agent or a
// contact reads only from the start of its open span in the room's record
// (a member added again, or a name used again, reads nothing of before);
// an operator reads the whole room. A member with no open span reads
// nothing (the bound is now) until the record holds it.
func (r *recordRooms) joined(key string, p rooms.Party) (time.Time, bool) {
	if p.Kind == rooms.KindUser && r.policy.Tier(p.Name) != rooms.TierContact {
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
	return ok && (owner == r.cfg.Self || r.pins.pinned(owner))
}

// recordJoins is the join bound with the rooms on records: the record's
// spans for an own key, the first-seen bound for a room of another owner,
// and now for any other key (fail closed).
type recordJoins struct{ r *recordRooms }

func (j recordJoins) joined(room string, p rooms.Party) (time.Time, bool) {
	if isOwnKey(room) {
		return j.r.joined(room, p)
	}
	if isJoinedKey(room) {
		return j.r.joinedBound(room, p), true
	}
	return j.r.b.now(), true
}
