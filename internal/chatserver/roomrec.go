package chatserver

// Room records on the server. A room is stored in
// its owner's store, and its record in records/ there:
//
//	records/<id>.json               the current record, as the owner signed it
//	records/<id>.<instance>.past    the record in which instance's span closed
//	records/<id>.views              each member's bounds in sequence numbers
//
// The server verifies every record at PUT with its own pins (rules 1 to 8
// of identity.VerifyRoom) and serves it byte for byte. A past member is
// served the record in which its span closed, never a later one; a member
// removed by a deletion, a past member's included, is served the tombstone.
// There is no DELETE: a deletion is the PUT of a tombstone, which drops the
// room's rows.
//
// A row's time is signed by its poster and may lie inside the clock's skew
// either way, so the server bounds what a member reads by sequence number
// too: from the room's top when its span opened, and for a past member up
// to the top when its span closed (views). A member is served the numbers
// of its rows less the first bound, so they do not tell how many rows came
// before it.

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/stevegeek/lever/v2/internal/fsutil"
	"github.com/stevegeek/lever/v2/internal/hostledger"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/ids"
)

const (
	recordsDir  = "records"
	recSuffix   = ".json"
	pastSuffix  = ".past"
	viewsSuffix = ".views"
)

// recordSet is the records of one owner's store, with an index in memory:
// the rev and digest of each record, its open entries and its past members.
// The records themselves stay on disk and are read for each use. Writes run
// under the owner's tenant.write; mu guards the index and the files against
// a read that races a write.
type recordSet struct {
	dir   string // <store>/records, made at the first write
	owner string

	mu    sync.RWMutex
	rooms map[string]*recEntry
}

// recEntry is the index of one room.
type recEntry struct {
	rev     uint64
	hash    string
	deleted bool
	time    time.Time
	cut     time.Time
	open    map[string]ed25519.PublicKey // instances with an open span: their open key
	from    map[string]uint64            // each open instance: the room's top when its span opened
	epoch   map[string]uint64            // each open instance: its numbering's epoch (newEpoch)
	born    uint64                       // the owner's numbering's epoch: when the room's rows began
	past    map[string]pastView          // the record each past member is served
}

// An epoch names one numbering of a caller's rows in a room. A member's
// numbers are relative to the room's top when its span opened, so a
// removal and a new span restart them; a deletion restarts the room's own.
// Every answer that carries numbers carries the epoch, and a reader that
// keeps a number resets it when the epoch changes. An epoch is the
// server's clock in nanoseconds when that numbering began (never two
// alike in one process), so it tells nothing of how many rows came
// before; 0 means not known (a store from before epochs).
var lastEpoch atomic.Uint64

func newEpoch() uint64 {
	for {
		last := lastEpoch.Load()
		n := max(uint64(time.Now().UnixNano()), last+1)
		if lastEpoch.CompareAndSwap(last, n) {
			return n
		}
	}
}

// pastView is what a past member is served: the record in which its span
// closed, and the rows numbered in (from, upto]; or, removed by a deletion
// (tomb), the tombstone that is the current record, and no rows.
type pastView struct {
	rev        uint64
	hash       string
	from, upto uint64
	epoch      uint64
	tomb       bool
}

// viewsJSON is records/<id>.views: the bounds of each member, open or
// past, and the members a deletion removed.
type viewsJSON struct {
	From  map[string]uint64 `json:"from"`
	Upto  map[string]uint64 `json:"upto"`
	Epoch map[string]uint64 `json:"epoch,omitempty"`
	Born  uint64            `json:"born,omitempty"`
	Tomb  []string          `json:"tomb"`
}

// bounds is what of a room's rows a view may read, besides its spans: none
// dated before cut (the current record's, which may be later than the one
// a past member is served) and only those numbered in (lo, hi].
type bounds struct {
	cut    time.Time
	lo, hi uint64
	epoch  uint64
}

// openRecords reads the index of the records in storeDir. A record that
// does not parse, or names another id than its file, is logged and left
// out: the room then has no record until its owner writes one again.
//
// An open member whose first bound the views do not hold (a write that
// stopped between the views and the record, or views that do not read)
// is bounded from the room's top now (top), never from 0, under a new
// epoch; the views are written again with that bound.
func openRecords(storeDir, owner string, top func(room string) (uint64, error)) (*recordSet, error) {
	rs := &recordSet{dir: filepath.Join(storeDir, recordsDir), owner: owner, rooms: map[string]*recEntry{}}
	entries, err := os.ReadDir(rs.dir)
	if errors.Is(err, os.ErrNotExist) {
		return rs, nil
	}
	if err != nil {
		return nil, fmt.Errorf("chatserver: records: %w", err)
	}
	if err := hostledger.CheckDir(rs.dir, "chat records"); err != nil {
		return nil, err
	}
	var pasts, views []string
	for _, e := range entries {
		name := e.Name()
		switch {
		case strings.HasSuffix(name, viewsSuffix):
			views = append(views, name)
		case strings.HasSuffix(name, recSuffix):
			id := strings.TrimSuffix(name, recSuffix)
			if owner, ok := ids.RoomOwner(id); !ok || owner != rs.owner {
				slog.Warn("chat server: a records file that names no room of its owner", "file", name)
				continue
			}
			b, err := fsutil.ReadRegularFile(filepath.Join(rs.dir, name), identity.MaxRecordBytes)
			var rec *identity.Record
			if err == nil {
				rec, err = identity.ParseRecord(b)
			}
			if err == nil && rec.ID != id {
				err = errors.New("the record names another id")
			}
			if err != nil {
				slog.Error("chat server: a stored record is not read", "room", id, "err", err)
				continue
			}
			rs.rooms[id] = indexOf(rec)
		case strings.HasSuffix(name, pastSuffix):
			pasts = append(pasts, name)
		}
	}
	vs := map[string]viewsJSON{}
	for _, name := range views {
		id := strings.TrimSuffix(name, viewsSuffix)
		e := rs.rooms[id]
		if e == nil {
			_ = os.Remove(filepath.Join(rs.dir, name))
			continue
		}
		var v viewsJSON
		b, err := fsutil.ReadRegularFile(filepath.Join(rs.dir, name), maxViewsFile)
		if err == nil {
			err = json.Unmarshal(b, &v)
		}
		if err != nil {
			// The open members are bounded from the top now (below);
			// the past members are served nothing.
			slog.Error("chat server: a room's views are not read", "room", id, "err", err)
			continue
		}
		vs[id] = v
		e.born = v.Born
		for inst := range e.open {
			if n, ok := v.From[inst]; ok {
				e.from[inst], e.epoch[inst] = n, v.Epoch[inst]
			}
		}
		if e.deleted {
			for _, inst := range v.Tomb {
				if ids.ValidInstance(inst) {
					e.past[inst] = pastView{rev: e.rev, hash: e.hash, tomb: true}
				}
			}
		}
	}
	for _, name := range pasts {
		id, inst, ok := splitPast(name)
		e := rs.rooms[id]
		if !ok || e == nil {
			_ = os.Remove(filepath.Join(rs.dir, name))
			continue
		}
		if e.deleted {
			_ = os.Remove(filepath.Join(rs.dir, name)) // a deletion serves the tombstone
			continue
		}
		upto, ok := vs[id].Upto[inst]
		if !ok {
			slog.Error("chat server: a past member's record has no bounds; it is not served", "room", id)
			continue
		}
		b, err := fsutil.ReadRegularFile(filepath.Join(rs.dir, name), identity.MaxRecordBytes)
		var rec *identity.Record
		if err == nil {
			rec, err = identity.ParseRecord(b)
		}
		if err != nil || rec.ID != id {
			slog.Error("chat server: a past member's record is not read", "room", id, "err", err)
			continue
		}
		e.past[inst] = pastView{rev: rec.Rev, hash: rec.DigestHex(), from: vs[id].From[inst], upto: upto,
			epoch: vs[id].Epoch[inst]}
	}
	for id, e := range rs.rooms {
		lost := false
		for inst := range e.open {
			if _, ok := e.from[inst]; ok || inst == owner {
				continue
			}
			n, err := top(id)
			if err != nil {
				return nil, err
			}
			e.from[inst], e.epoch[inst] = n, newEpoch()
			lost = true
		}
		if !lost {
			continue
		}
		slog.Warn("chat server: a room's views lack an open member's bound; it reads from the top now", "room", id)
		if err := rs.writeViews(id, e); err != nil {
			// The bound holds for this run; the next start sets it again.
			slog.Error("chat server: write a room's views", "room", id, "err", err)
		}
	}
	return rs, nil
}

// writeViews writes records/<id>.views for e.
func (rs *recordSet) writeViews(id string, e *recEntry) error {
	vj := viewsJSON{From: map[string]uint64{}, Upto: map[string]uint64{}, Epoch: map[string]uint64{}, Born: e.born, Tomb: []string{}}
	for inst, n := range e.from {
		vj.From[inst], vj.Epoch[inst] = n, e.epoch[inst]
	}
	for inst, p := range e.past {
		if p.tomb {
			vj.Tomb = append(vj.Tomb, inst)
			continue
		}
		vj.From[inst], vj.Upto[inst], vj.Epoch[inst] = p.from, p.upto, p.epoch
	}
	slices.Sort(vj.Tomb)
	vb, err := json.Marshal(vj)
	if err != nil {
		return err
	}
	return writeRecordFile(rs.viewsFile(id), vb)
}

// maxViewsFile bounds a views file: 16 entries of two numbers each.
const maxViewsFile = 16 << 10

// splitPast parses "<id>.<instance>.past".
func splitPast(name string) (id, inst string, ok bool) {
	base := strings.TrimSuffix(name, pastSuffix)
	const n = 36
	if len(base) < n+2 || base[len(base)-n-1] != '.' {
		return "", "", false
	}
	id, inst = base[:len(base)-n-1], base[len(base)-n:]
	return id, inst, ids.ValidRoom(id) && ids.ValidInstance(inst)
}

// indexOf is the index of a record, with no past members.
func indexOf(rec *identity.Record) *recEntry {
	e := &recEntry{rev: rec.Rev, hash: rec.DigestHex(), deleted: rec.Deleted, time: rec.Time, cut: rec.Cut,
		open: map[string]ed25519.PublicKey{}, from: map[string]uint64{}, epoch: map[string]uint64{}, past: map[string]pastView{}}
	for _, m := range rec.Members {
		if m.Open() {
			e.open[m.Instance] = m.OpenKey()
		}
	}
	return e
}

func (rs *recordSet) currentFile(id string) string { return filepath.Join(rs.dir, id+recSuffix) }

func (rs *recordSet) pastFile(id, inst string) string {
	return filepath.Join(rs.dir, id+"."+inst+pastSuffix)
}

func (rs *recordSet) viewsFile(id string) string { return filepath.Join(rs.dir, id+viewsSuffix) }

// view is how a caller stands to a room.
type view int

const (
	viewNone   view = iota // no entry, or no record
	viewOwner              // the room's owner
	viewMember             // an open span
	viewPast               // a closed span, or removed by a deletion
)

// expired reports whether e is a tombstone past its keep time: it counts as
// gone even before the next write removes it.
func (e *recEntry) expired(now time.Time) bool {
	return e.deleted && now.Sub(e.time) > TombstoneKeep
}

// viewLocked is caller's view of room id, the file and triple of the
// record it is served, and the bounds of the rows it reads. key is the
// caller's key as the server pins it now: an open entry admits the caller
// only when its open key is that key, so an instance id pinned again
// under a new key has no view of a room until the owner signs a record
// with the new key. Caller holds rs.mu.
func (rs *recordSet) viewLocked(id, caller string, key ed25519.PublicKey, now time.Time) (view, string, RoomTriple, bounds) {
	e := rs.rooms[id]
	all := bounds{hi: math.MaxUint64}
	if e != nil {
		all.cut = e.cut
	}
	switch {
	case e == nil || e.expired(now):
		return viewNone, "", RoomTriple{}, bounds{}
	case caller == rs.owner:
		all.epoch = e.born
		return viewOwner, rs.currentFile(id), RoomTriple{ID: id, Rev: e.rev, Hash: e.hash, Epoch: e.born}, all
	case e.open[caller] != nil:
		if len(key) != ed25519.PublicKeySize || !e.open[caller].Equal(key) {
			return viewNone, "", RoomTriple{}, bounds{}
		}
		all.lo, all.epoch = e.from[caller], e.epoch[caller]
		return viewMember, rs.currentFile(id), RoomTriple{ID: id, Rev: e.rev, Hash: e.hash, Epoch: all.epoch}, all
	}
	if p, ok := e.past[caller]; ok {
		if p.tomb {
			return viewPast, rs.currentFile(id), RoomTriple{ID: id, Rev: e.rev, Hash: e.hash}, bounds{cut: e.cut}
		}
		return viewPast, rs.pastFile(id, caller), RoomTriple{ID: id, Rev: p.rev, Hash: p.hash, Epoch: p.epoch},
			bounds{cut: e.cut, lo: p.from, hi: p.upto, epoch: p.epoch}
	}
	return viewNone, "", RoomTriple{}, bounds{}
}

// served is the record caller is served of room id, as stored, its view
// and the bounds of its rows; viewNone with no bytes when there is none.
func (rs *recordSet) served(id, caller string, key ed25519.PublicKey, now time.Time) (view, *identity.Record, []byte, bounds, error) {
	rs.mu.RLock()
	defer rs.mu.RUnlock()
	v, file, _, bd := rs.viewLocked(id, caller, key, now)
	if v == viewNone {
		return viewNone, nil, nil, bounds{}, nil
	}
	b, err := fsutil.ReadRegularFile(file, identity.MaxRecordBytes)
	if err != nil {
		return viewNone, nil, nil, bounds{}, fmt.Errorf("chatserver: records: %w", err)
	}
	rec, err := identity.ParseRecord(b)
	if err != nil {
		return viewNone, nil, nil, bounds{}, fmt.Errorf("chatserver: records: %s: %w", id, err)
	}
	return v, rec, b, bd, nil
}

// current is the stored record of id, or nil. An expired tombstone is
// included, but the one caller (putRecord) prunes those first: past its
// keep time a tombstone is no floor.
func (rs *recordSet) current(id string) (*identity.Record, error) {
	rs.mu.RLock()
	defer rs.mu.RUnlock()
	if rs.rooms[id] == nil {
		return nil, nil
	}
	b, err := fsutil.ReadRegularFile(rs.currentFile(id), identity.MaxRecordBytes)
	if err != nil {
		return nil, fmt.Errorf("chatserver: records: %w", err)
	}
	rec, err := identity.ParseRecord(b)
	if err != nil {
		return nil, fmt.Errorf("chatserver: records: %s: %w", id, err)
	}
	return rec, nil
}

// list is caller's page of the owner's rooms above after.
func (rs *recordSet) list(caller string, key ed25519.PublicKey, after string, now time.Time) RoomList {
	rs.mu.RLock()
	defer rs.mu.RUnlock()
	idsAbove := make([]string, 0, len(rs.rooms))
	for id := range rs.rooms {
		if id > after {
			idsAbove = append(idsAbove, id)
		}
	}
	slices.Sort(idsAbove)
	out := RoomList{Rooms: []RoomTriple{}}
	for _, id := range idsAbove {
		v, _, tr, _ := rs.viewLocked(id, caller, key, now)
		if v == viewNone {
			continue
		}
		if len(out.Rooms) == MaxRoomList {
			out.More = true
			break
		}
		out.Rooms = append(out.Rooms, tr)
	}
	return out
}

// counts is the owner's records that are not tombstones, and its
// tombstones, an expired one not counted.
func (rs *recordSet) counts(now time.Time) (live, tombs int) {
	rs.mu.RLock()
	defer rs.mu.RUnlock()
	for _, e := range rs.rooms {
		switch {
		case !e.deleted:
			live++
		case !e.expired(now):
			tombs++
		}
	}
	return live, tombs
}

// prune removes the tombstones past their keep time, with their past
// members' records, and answers their ids.
func (rs *recordSet) prune(now time.Time) []string {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	var gone []string
	for id, e := range rs.rooms {
		if !e.expired(now) {
			continue
		}
		if err := os.Remove(rs.currentFile(id)); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Error("chat server: remove an old tombstone", "room", id, "err", err)
			continue
		}
		for inst := range e.past {
			_ = os.Remove(rs.pastFile(id, inst))
		}
		_ = os.Remove(rs.viewsFile(id))
		delete(rs.rooms, id)
		gone = append(gone, id)
	}
	return gone
}

// put stores rec (its signed bytes b) over old (nil for a new id) and the
// records its past members are served; top is the room's top sequence
// number now. Caller holds the owner's write lock.
//
// A member whose span closes in rec is served rec from then on, and the
// rows up to top; one whose span was already closed keeps the record it
// had, or, with none (a write that failed), is served nothing: never a
// later record. A member whose span opens in rec reads the rows after top.
// A deletion serves the tombstone to every member of old, open or past.
// Past members are only the closed entries of the current record (or,
// after a deletion, those the deletion removed), so there are at most 16.
//
// The views and the past members' records are written before the current
// record, and a failed write refuses the whole PUT: a past member is never
// left to be served a record later than the one in which its span closed.
func (rs *recordSet) put(old, rec *identity.Record, b []byte, top uint64) error {
	if err := os.MkdirAll(rs.dir, 0o700); err != nil {
		return fmt.Errorf("chatserver: records: %w", err)
	}
	if err := hostledger.CheckDir(rs.dir, "chat records"); err != nil {
		return err
	}
	rs.mu.Lock()
	defer rs.mu.Unlock()
	prev := rs.rooms[rec.ID]
	had := func(inst string) (pastView, bool) {
		if prev == nil {
			return pastView{}, false
		}
		p, ok := prev.past[inst]
		return p, ok
	}
	// from is the first bound of m's span and its epoch: kept while the
	// span is the one old held open (moved up by a raised cut or not), else the room's top now, under a new
	// epoch.
	from := func(m identity.Member) (uint64, uint64) {
		if om, ok := entryOf(old, m.Instance); ok && prev != nil && om.Open() && (om.Since.Equal(m.Since) || m.Span.CarriedFrom(om.Span, rec.Cut)) {
			if n, ok := prev.from[m.Instance]; ok {
				return n, prev.epoch[m.Instance]
			}
		}
		return top, newEpoch()
	}
	e := indexOf(rec)
	// The owner's numbering goes on while the room does; a deletion drops
	// its rows and its top, so a room made again starts a new one.
	if prev != nil && !prev.deleted && !rec.Deleted {
		e.born = prev.born
	} else {
		e.born = newEpoch()
	}
	var write []string // members served rec as past members
	owner := rec.Owner()
	if rec.Deleted {
		tomb := pastView{rev: rec.Rev, hash: e.hash, tomb: true}
		if old != nil {
			for _, m := range old.Members {
				if _, ok := had(m.Instance); m.Instance != owner && (m.Open() || ok) {
					e.past[m.Instance] = tomb
				}
			}
			if old.Deleted && prev != nil {
				for inst := range prev.past {
					e.past[inst] = tomb
				}
			}
		}
	} else {
		for _, m := range rec.Members {
			switch {
			case m.Instance == owner:
			case m.Open():
				e.from[m.Instance], e.epoch[m.Instance] = from(m)
			default:
				if om, ok := entryOf(old, m.Instance); ok && !om.Open() {
					if p, ok := had(m.Instance); ok && !p.tomb {
						e.past[m.Instance] = p
					}
					continue
				}
				write = append(write, m.Instance)
				n, ep := from(m)
				e.past[m.Instance] = pastView{rev: rec.Rev, hash: e.hash, from: n, upto: top, epoch: ep}
			}
		}
	}
	if err := rs.writeViews(rec.ID, e); err != nil {
		return err
	}
	for _, inst := range write {
		if err := writeRecordFile(rs.pastFile(rec.ID, inst), b); err != nil {
			return err
		}
	}
	if err := writeRecordFile(rs.currentFile(rec.ID), b); err != nil {
		return err
	}
	if prev != nil {
		for inst := range prev.past {
			if p, keep := e.past[inst]; !keep || p.tomb {
				_ = os.Remove(rs.pastFile(rec.ID, inst))
			}
		}
	}
	rs.rooms[rec.ID] = e
	return nil
}

// writeRecordFile writes one file of records/, atomically. A variable so a
// test can make a write fail.
var writeRecordFile = func(path string, b []byte) error {
	if err := fsutil.WriteFileAtomic(path, b, 0o600); err != nil {
		return fmt.Errorf("chatserver: records: %w", err)
	}
	return nil
}

func entryOf(r *identity.Record, inst string) (identity.Member, bool) {
	if r == nil {
		return identity.Member{}, false
	}
	return r.Entry(inst)
}

// trust is what the server knows of keys: its served list, and in local
// mode the supervising instance's key. It never trusts a key a record
// carries.
func (s *Server) trust() identity.Trust {
	t := identity.Trust{Pins: map[string]ed25519.PublicKey{}}
	if s.reg != nil {
		for _, p := range s.reg.Pins() {
			t.Pins[p.ID] = p.Key
		}
	}
	if s.cfg.Local != "" && len(s.cfg.SupervisorKey) == ed25519.PublicKeySize {
		t.Pins[s.cfg.Local] = s.cfg.SupervisorKey
	}
	return t
}

// pinKey is instance's key as the server pins it, or nil.
func (s *Server) pinKey(instance string) ed25519.PublicKey {
	return s.trust().Pins[instance]
}

// tenant is instance's store, or nil when the server does not serve it.
func (s *Server) tenant(instance string) *tenant {
	s.tenantsMu.RLock()
	defer s.tenantsMu.RUnlock()
	return s.tenants[instance]
}

// ownerOf is the owner's store of room id, or answers the refusal: 400 for
// an id that is not a room id, 404 for an owner the server does not serve
// or a store that holds no records.
func (s *Server) ownerOf(w http.ResponseWriter, id string) (*tenant, bool) {
	owner, ok := ids.RoomOwner(id)
	if !ok {
		refuse(w, http.StatusBadRequest, WordBadRequest, "not a room id")
		return nil, false
	}
	t := s.tenant(owner)
	if t == nil || t.recs == nil {
		refuse(w, http.StatusNotFound, WordNotFound, "")
		return nil, false
	}
	return t, true
}

// listRooms answers GET /v1/rooms?owner=<id>[&after=<id>]: the caller's
// view of that owner's rooms (3.1): the owner gets every room it owns, a
// member or past member the rooms where it has an entry, anyone else
// nothing. Triples only, so a page is far below MaxResponse.
func (s *Server) listRooms(w http.ResponseWriter, r *http.Request) {
	who, ten, ok := s.tenantOf(w, r)
	if !ok || !noBody(w, r) {
		return
	}
	owner, after, ok := listQuery(r.URL)
	if !ok {
		refuse(w, http.StatusBadRequest, WordBadRequest, "the query takes owner (an instance id) and after (a room id of that owner), each once")
		return
	}
	if !s.chargeRoomRead(w, who, ten, owner) {
		return
	}
	t := s.tenant(owner)
	if t == nil || t.recs == nil {
		writeJSON(w, RoomList{Rooms: []RoomTriple{}})
		return
	}
	writeJSON(w, t.recs.list(who.Instance, s.pinKey(who.Instance), after, s.now()))
}

// listQuery parses the list query strictly.
func listQuery(u *url.URL) (owner, after string, ok bool) {
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return "", "", false
	}
	for k, v := range q {
		if (k != "owner" && k != "after") || len(v) != 1 {
			return "", "", false
		}
	}
	owner = q.Get("owner")
	if !ids.ValidInstance(owner) {
		return "", "", false
	}
	if a, there := q["after"]; there {
		o, ok := ids.RoomOwner(a[0])
		if !ok || o != owner {
			return "", "", false
		}
		after = a[0]
	}
	return owner, after, true
}

// getRecord answers GET /v1/rooms/{id}: the record the caller is served,
// byte for byte as its owner signed it.
func (s *Server) getRecord(w http.ResponseWriter, r *http.Request) {
	who, ten, ok := s.tenantOf(w, r)
	if !ok || !noBody(w, r) {
		return
	}
	t, ok := s.ownerOf(w, r.PathValue("room"))
	if !ok || !s.chargeRoomRead(w, who, ten, t.instance) {
		return
	}
	v, _, b, _, err := t.recs.served(r.PathValue("room"), who.Instance, s.pinKey(who.Instance), s.now())
	if err != nil {
		slog.Error("chat server: read a record", "err", err)
		refuse(w, http.StatusInternalServerError, WordStore, "")
		return
	}
	if v == viewNone {
		refuse(w, http.StatusNotFound, WordNotFound, "")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}

// putRecord answers PUT /v1/rooms/{id}: the owner writes a record (3.1).
// Only the owner may; the record must pass rules 1 to 8 with the server's
// pins and the stored record as the floor, name only instances the server
// serves with an open span, start no span of another instance outside the
// clock's skew, end no span in the future, and fit the bounds of 3.2. A
// tombstone drops the room's rows and files; a raised cut drops the rows
// before it and the files only they named.
func (s *Server) putRecord(w http.ResponseWriter, r *http.Request) {
	who, _, ok := s.tenantOf(w, r)
	if !ok {
		return
	}
	id := r.PathValue("room")
	owner, ok := ids.RoomOwner(id)
	if !ok {
		refuse(w, http.StatusBadRequest, WordBadRequest, "not a room id")
		return
	}
	if owner != who.Instance {
		refuse(w, http.StatusForbidden, WordForbidden, "only the room's owner writes its record")
		return
	}
	t := s.tenant(owner)
	if t == nil || t.recs == nil {
		refuse(w, http.StatusNotFound, WordNotFound, "")
		return
	}
	b, ok := readRecordBody(w, r)
	if !ok {
		return
	}
	if pr, err := identity.ParseRecord(b); err != nil {
		s.recordRefused(w, err)
		return
	} else if pr.ID != id {
		refuse(w, http.StatusBadRequest, WordBadRequest, "the record names another room")
		return
	}
	t.write.Lock()
	defer t.write.Unlock()
	now := s.now()
	for _, gone := range t.recs.prune(now) {
		if t.guests != nil {
			t.guests.drop(gone, now)
		}
	}
	old, err := t.recs.current(id)
	if err != nil {
		slog.Error("chat server: read a record", "err", err)
		refuse(w, http.StatusInternalServerError, WordStore, "")
		return
	}
	rec, err := identity.VerifyRoom(b, s.trust(), identity.VerifyCheck{Now: now, Floor: old})
	if err != nil {
		s.recordRefused(w, err)
		return
	}
	if old != nil && rec.Rev == old.Rev {
		// The same record again (rule 8 let it through): nothing changes.
		writeJSON(w, PutAnswer{Rev: rec.Rev})
		return
	}
	for _, inst := range rec.OpenInstances() {
		if s.tenant(inst) == nil {
			refuse(w, http.StatusForbidden, WordForbidden, "the record names an instance this server does not serve")
			return
		}
	}
	if why := backdated(old, rec, now); why != "" {
		refuse(w, http.StatusBadRequest, WordBadRequest, why)
		return
	}
	if rec.Deleted && now.Sub(rec.Time) > identity.RecordSkew {
		// A tombstone older than that would be pruned early, and the
		// floor it keeps with it.
		refuse(w, http.StatusBadRequest, WordBadRequest, "a tombstone is dated inside the server's clock skew")
		return
	}
	live, tombs := t.recs.counts(now)
	wasLive, wasTomb := old != nil && !old.Deleted, old != nil && old.Deleted
	switch {
	case !rec.Deleted && !wasLive && live >= liveRecordsMax:
		refuse(w, http.StatusInsufficientStorage, WordFull, fmt.Sprintf("the instance has its %d rooms", liveRecordsMax))
		return
	case !rec.Deleted && !wasLive && t.quota != nil && live >= t.quota.Rooms:
		// quota.rooms: the instance's own rooms that are not deleted.
		refuse(w, http.StatusInsufficientStorage, WordFull, fmt.Sprintf("the instance's quota of %d rooms is used", t.quota.Rooms))
		return
	case rec.Deleted && !wasTomb && tombs >= tombstonesMax:
		refuse(w, http.StatusInsufficientStorage, WordFull, fmt.Sprintf("the instance has its %d deleted rooms; one is removed %v after it was deleted", tombstonesMax, TombstoneKeep))
		return
	}
	if !t.chargeRecord(w, now) {
		return
	}
	top, err := t.store.Top(id)
	if err != nil {
		storeErr(w, "record", err)
		return
	}
	if err := t.recs.put(old, rec, b, top); err != nil {
		slog.Error("chat server: write a record", "err", err)
		refuse(w, http.StatusInternalServerError, WordStore, "")
		return
	}
	if err := s.dropRows(t, rec, old, now); err != nil {
		// Readers filter by the current cut, so no row is served; the
		// next raised cut or the next start removes them.
		slog.Error("chat server: drop a room's rows", "room", id, "err", err)
	}
	s.sweepRoom(t, id)
	writeJSON(w, PutAnswer{Rev: rec.Rev})
}

// dropRows deletes a room's rows that no reader may see after rec: all of
// them for a tombstone, and those dated before a raised cut (3.1). The
// room keeps its top number, so the bounds of its members still hold.
// Caller holds the owner's write lock.
func (s *Server) dropRows(t *tenant, rec, old *identity.Record, now time.Time) error {
	var err error
	switch {
	case rec.Deleted:
		if t.guests != nil {
			t.guests.drop(rec.ID, now)
		}
		err = t.store.DeleteRoom(rec.ID)
	case old == nil || rec.Cut.After(old.Cut):
		var n int
		if n, err = t.store.DeleteBefore(rec.ID, rec.Cut); n == 0 {
			return err
		}
		if t.guests != nil {
			if serr := t.guests.scan([]string{rec.ID}, now); serr != nil && err == nil {
				err = serr
			}
		}
	default:
		return nil
	}
	// The store's size is read from disk again at the next write.
	t.mu.Lock()
	t.read = time.Time{}
	t.mu.Unlock()
	return err
}

// readRecordBody reads a PUT body: application/json, at most
// identity.MaxRecordBytes, kept byte for byte (the record must already be
// canonical; ParseRecord checks).
func readRecordBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		refuse(w, http.StatusBadRequest, WordBadRequest, "the body must be application/json")
		return nil, false
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, identity.MaxRecordBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			refuse(w, http.StatusRequestEntityTooLarge, WordTooLarge, fmt.Sprintf("a record is at most %d bytes", identity.MaxRecordBytes))
			return nil, false
		}
		refuse(w, http.StatusBadRequest, WordBadRequest, "the body could not be read")
		return nil, false
	}
	return b, true
}

// recordRefused answers a record VerifyRoom refused: 409 for rule 8 (the
// server holds a later or another record at this rev, which an equal rev
// also counts), 403 for the key rules 4 to 6, 400 for the rest. The key
// rules answer one fixed text, so an owner cannot test a key against the
// server's pins or learn which instances it pins.
func (s *Server) recordRefused(w http.ResponseWriter, err error) {
	if errors.Is(err, identity.ErrEqualRev) {
		s.equalRev.Add(1)
	}
	switch identity.RecordRule(err) {
	case 8:
		refuse(w, http.StatusConflict, WordConflict, err.Error())
	case 4, 5, 6:
		refuse(w, http.StatusForbidden, WordForbidden, "the record's signature or keys do not match the keys this server pins")
	default:
		refuse(w, http.StatusBadRequest, WordBadRequest, err.Error())
	}
}

// backdated is why rec moves a span of another instance's entry where the
// owner may not, or ends any span in the future; "" when it does neither.
// The owner may backdate its own entry (to cut, which rule 2 checks);
// another instance's read bound must not reach into rows it never saw. So
// a span of another instance that the stored record does not hold must
// start inside the skew of the server's clock, and one the stored record
// holds closed keeps its until: it is not opened again or moved. No span
// ends later than the skew ahead of the clock: a span that is closed for
// the server must not hold the times of rows posted later.
func backdated(old, rec *identity.Record, now time.Time) string {
	owner := rec.Owner()
	ahead := now.Add(identity.RecordSkew)
	key := func(kind, name string, since time.Time) string {
		return kind + "\x00" + name + "\x00" + identity.FormatSignedTime(since)
	}
	for _, m := range rec.Members {
		var spans []struct {
			kind, name string
			sp         identity.Span
		}
		add := func(kind, name string, sp identity.Span) {
			spans = append(spans, struct {
				kind, name string
				sp         identity.Span
			}{kind, name, sp})
		}
		add("i", "", m.Span)
		for _, k := range m.Keys {
			add("k", base64.StdEncoding.EncodeToString(k.Key), k.Span)
		}
		for _, a := range m.Agents {
			add("a", a.Name, a.Span)
		}
		for _, p := range m.People {
			add("p", p.Name, p.Span)
		}
		for _, x := range spans {
			if x.sp.Until.After(ahead) {
				return "a span of " + m.Instance + " ends ahead of the server's clock"
			}
		}
		if m.Instance == owner {
			continue
		}
		known := map[string]time.Time{} // the spans old holds: their until
		if om, ok := entryOf(old, m.Instance); ok {
			// A raised cut moves the span that holds it up to it: the same
			// span, however long ago the cut was.
			hold := func(kind, name string, sp identity.Span) {
				known[key(kind, name, sp.Since)] = sp.Until
				if (identity.Span{Since: rec.Cut}).CarriedFrom(sp, rec.Cut) {
					known[key(kind, name, rec.Cut)] = sp.Until
				}
			}
			hold("i", "", om.Span)
			for _, k := range om.Keys {
				hold("k", base64.StdEncoding.EncodeToString(k.Key), k.Span)
			}
			for _, a := range om.Agents {
				hold("a", a.Name, a.Span)
			}
			for _, p := range om.People {
				hold("p", p.Name, p.Span)
			}
		}
		what := map[string]string{"i": "the entry", "k": "a key span", "a": "an agent span", "p": "a login span"}
		for _, x := range spans {
			until, ok := known[key(x.kind, x.name, x.sp.Since)]
			switch {
			case ok && !until.IsZero() && !until.Equal(x.sp.Until):
				return what[x.kind] + " of " + m.Instance + " was closed: it is not opened again or moved"
			case ok:
			default:
				if d := now.Sub(x.sp.Since); d > identity.RecordSkew || d < -identity.RecordSkew {
					return what[x.kind] + " of " + m.Instance + " starts outside the server's clock skew"
				}
			}
		}
	}
	return ""
}
