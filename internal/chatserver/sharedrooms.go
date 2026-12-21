package chatserver

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/stevegeek/lever/internal/fsutil"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
)

// Shared rooms (T2031, stage 3; T2083): a room on a central server that more
// than one of its instances may read and post in. A room is made on the
// server's admin socket, in one of two ways: `lever chat admin room` makes an
// empty room and adds members one by one (create, setMember), and a hub
// instance's broker opens a room with all its members at once (open), which
// marks the room with the hub's id and holds it to a smaller shape. Each
// member is an instance and the agents of it that may be in the room; nothing
// is shared by default. A shared room's id is owned by the server
// (ids.Room(<server id>, "shared:<random>")), its messages live in one store
// of the server's own (<state>/shared/), and a message in it is signed by the
// instance that posted it, as ever. Deleting a room deletes its messages.
//
// What the server decides is who may touch the room and who may be named in
// it. What each message means to its reader (information from another
// instance, never an instruction) is the reader's broker's to enforce.

// Limits of the shared rooms.
const (
	MaxSharedRooms   = 64
	MaxRoomMembers   = 16
	MaxMemberAgents  = 32
	MaxSharedNameLen = 64

	// MaxHubMembers and MaxHubAgents bound a room a hub opened, on open and
	// on every later change: a post to the whole room then names at most
	// 7*8 = 56 agents of other instances, under msgstore.MaxParties.
	MaxHubMembers = 8
	MaxHubAgents  = 8

	// MaxBookMembers and MaxBookAgents bound the whole book: the member
	// entries and the agent names over all rooms. They keep the book file
	// far under its 4 MiB read cap and the directory answer under
	// MaxResponse, whatever room holds them.
	MaxBookMembers = 256
	MaxBookAgents  = 1024
)

const sharedFile = "shared-rooms.json"

// Errors of the shared-room admin.
var (
	ErrNoRoom      = errors.New("chatserver: no such shared room")
	ErrNotServed   = errors.New("chatserver: the instance is not one this server serves")
	ErrRoomLimit   = errors.New("chatserver: the server keeps as many shared rooms as it may")
	ErrMemberLimit = errors.New("chatserver: the room has as many members as it may")
	ErrBadRoom     = errors.New("chatserver: not a valid shared room name or agent list")
	ErrBookFull    = errors.New("chatserver: the shared rooms hold as many members or agents as the server keeps")
)

// SharedMember is an instance in a shared room and the agents of it that may
// be named in the room (by their local names).
type SharedMember struct {
	Instance string   `json:"instance"`
	Agents   []string `json:"agents"`
}

// SharedRoom is one shared room.
type SharedRoom struct {
	ID      string         `json:"id"`
	Name    string         `json:"name"`
	Members []SharedMember `json:"members"`
	Created time.Time      `json:"created"`
	// Hub is the instance whose broker opened the room (open), or "" for a
	// room made with `lever chat admin`. A hub's room keeps the hub shape
	// (MaxHubMembers, MaxHubAgents).
	Hub string `json:"hub,omitempty"`
}

// bookFits reports whether rooms stay within the book's budget.
func bookFits(rooms []SharedRoom) bool {
	members, agents := 0, 0
	for _, r := range rooms {
		members += len(r.Members)
		for _, m := range r.Members {
			agents += len(m.Agents)
		}
	}
	return members <= MaxBookMembers && agents <= MaxBookAgents
}

// hubShape reports whether members fit a hub's room.
func hubShape(members []SharedMember) bool {
	if len(members) > MaxHubMembers {
		return false
	}
	for _, m := range members {
		if len(m.Agents) > MaxHubAgents {
			return false
		}
	}
	return true
}

// sameMembers reports whether two member lists are the same.
func sameMembers(a, b []SharedMember) bool {
	return slices.EqualFunc(a, b, func(x, y SharedMember) bool {
		return x.Instance == y.Instance && slices.Equal(x.Agents, y.Agents)
	})
}

func (r SharedRoom) member(instance string) (SharedMember, bool) {
	for _, m := range r.Members {
		if m.Instance == instance {
			return m, true
		}
	}
	return SharedMember{}, false
}

// allows reports whether the party (an agent of member instance) may be named
// in the room. Users of a member instance may always be.
func (m SharedMember) allows(p ids.Party) bool {
	if p.Instance != m.Instance {
		return false
	}
	switch p.Kind {
	case ids.KindUser:
		return true
	case ids.KindAgent:
		return slices.Contains(m.Agents, p.Name)
	}
	return false
}

type sharedFileJSON struct {
	V     int          `json:"v"`
	Rooms []SharedRoom `json:"rooms"`
}

// sharedBook is the server's shared rooms, kept in <state>/shared-rooms.json
// (0600, atomic). Reads (every request to a shared room) are by snapshot.
type sharedBook struct {
	path  string
	mu    sync.Mutex
	rooms []SharedRoom
	// server is the id that owns every shared room's id.
	server string
	now    func() time.Time
	// missing: there was no file at open (a new server, or a state
	// directory restored without it).
	missing bool
}

// pruneShared removes, at open, the messages of the shared rooms the book
// no longer holds (deleted by a server that stopped before its messages
// were). With no book file it removes nothing and says so when the store
// holds rooms: a state directory restored without the file must not lose
// every shared room's messages. A room directory it cannot read is kept.
func pruneShared(st *msgstore.Store, book *sharedBook) error {
	if book.missing {
		if n, _, err := st.Usage(); err != nil {
			return err
		} else if n > 0 {
			slog.Warn("chat server: the shared rooms file is missing but the shared store holds rooms; their messages are kept, not pruned",
				"file", book.path, "rooms", n)
		}
		return nil
	}
	removed, unread, err := st.Prune(func(room string) bool { _, ok := book.get(room); return ok })
	if err != nil {
		return err
	}
	if removed > 0 {
		slog.Info("chat server: removed the messages of deleted shared rooms", "rooms", removed)
	}
	if unread > 0 {
		slog.Warn("chat server: some shared room directories could not be read; they are kept, not pruned", "rooms", unread)
	}
	return nil
}

func openSharedBook(dir, server string, now func() time.Time) (*sharedBook, error) {
	b := &sharedBook{path: dir + "/" + sharedFile, server: server, now: now}
	raw, err := fsutil.ReadRegularFile(b.path, 4<<20)
	if errors.Is(err, os.ErrNotExist) {
		b.missing = true
		return b, nil
	}
	if err != nil {
		return nil, fmt.Errorf("chatserver: the shared rooms: %w", err)
	}
	var f sharedFileJSON
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil || f.V != 1 || len(f.Rooms) > MaxSharedRooms {
		return nil, fmt.Errorf("chatserver: the shared rooms file %s is not one this server wrote", b.path)
	}
	if !bookFits(f.Rooms) {
		return nil, fmt.Errorf("chatserver: the shared rooms file %s holds more than %d members or %d agents in all; "+
			"remove members or rooms from it by hand (with the server stopped) to fit", b.path, MaxBookMembers, MaxBookAgents)
	}
	seen := map[string]bool{}
	for _, r := range f.Rooms {
		if owner, ok := ids.RoomOwner(r.ID); !ok || owner != server || seen[r.ID] || !validRoomName(r.Name) || len(r.Members) > MaxRoomMembers ||
			r.Hub != "" && (!ids.ValidInstance(r.Hub) || !hubShape(r.Members)) {
			return nil, fmt.Errorf("chatserver: the shared rooms file %s holds a room it cannot read", b.path)
		}
		seen[r.ID] = true
		in := map[string]bool{}
		for _, m := range r.Members {
			if !ids.ValidInstance(m.Instance) || in[m.Instance] || !validAgents(m.Agents) {
				return nil, fmt.Errorf("chatserver: the shared rooms file %s holds a member it cannot read", b.path)
			}
			in[m.Instance] = true
		}
	}
	b.rooms = f.Rooms
	return b, nil
}

func validRoomName(s string) bool {
	if s == "" || len(s) > MaxSharedNameLen {
		return false
	}
	for _, r := range s {
		if r < ' ' || r == 0x7f || r > 0x7e && r < 0xa0 {
			return false
		}
	}
	return true
}

func validAgents(a []string) bool {
	if len(a) > MaxMemberAgents {
		return false
	}
	seen := map[string]bool{}
	for _, n := range a {
		if !ids.ValidSlug(n) || seen[n] {
			return false
		}
		seen[n] = true
	}
	return true
}

func (b *sharedBook) saveLocked() error {
	f := sharedFileJSON{V: 1, Rooms: b.rooms}
	if f.Rooms == nil {
		f.Rooms = []SharedRoom{}
	}
	raw, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(b.path, append(raw, '\n'), 0o600)
}

// list is a copy of the rooms.
func (b *sharedBook) list() []SharedRoom {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]SharedRoom, len(b.rooms))
	for i, r := range b.rooms {
		r.Members = slices.Clone(r.Members)
		out[i] = r
	}
	return out
}

// get is a copy of the room with id.
func (b *sharedBook) get(id string) (SharedRoom, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, r := range b.rooms {
		if r.ID == id {
			r.Members = slices.Clone(r.Members)
			return r, true
		}
	}
	return SharedRoom{}, false
}

// create makes a room with no members.
func (b *sharedBook) create(name string) (SharedRoom, error) {
	if !validRoomName(name) {
		return SharedRoom{}, ErrBadRoom
	}
	return b.add(SharedRoom{Name: name, Members: []SharedMember{}})
}

// open makes a hub's room with all its members in one save: the room and
// its members are there, or nothing is. The hub must be one of the members;
// the room keeps the hub shape. Whether each member is served is the
// server's check (Server.OpenSharedRoom).
func (b *sharedBook) open(name, hub string, members []SharedMember) (SharedRoom, error) {
	if !validRoomName(name) || !ids.ValidInstance(hub) || len(members) == 0 || !hubShape(members) {
		return SharedRoom{}, ErrBadRoom
	}
	in := map[string]bool{}
	ms := make([]SharedMember, 0, len(members))
	for _, m := range members {
		if !ids.ValidInstance(m.Instance) || in[m.Instance] || !validAgents(m.Agents) {
			return SharedRoom{}, ErrBadRoom
		}
		in[m.Instance] = true
		agents := slices.Clone(m.Agents)
		if agents == nil {
			agents = []string{}
		}
		ms = append(ms, SharedMember{Instance: m.Instance, Agents: agents})
	}
	if !in[hub] {
		return SharedRoom{}, ErrBadRoom
	}
	return b.add(SharedRoom{Name: name, Members: ms, Hub: hub})
}

// add saves r as a new room under a fresh id, within the room limit and the
// book's budget. Its id is random, so a deleted room's id is never made
// again and no one can guess a room's id from its name.
func (b *sharedBook) add(r SharedRoom) (SharedRoom, error) {
	var rnd [16]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return SharedRoom{}, err
	}
	r.ID = ids.Room(b.server, "shared:"+hex.EncodeToString(rnd[:]))
	r.Created = b.now().UTC()
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.rooms) >= MaxSharedRooms {
		return SharedRoom{}, ErrRoomLimit
	}
	rooms := append(slices.Clone(b.rooms), r)
	if !bookFits(rooms) {
		return SharedRoom{}, ErrBookFull
	}
	prev := b.rooms
	b.rooms = rooms
	if err := b.saveLocked(); err != nil {
		b.rooms = prev
		return SharedRoom{}, err
	}
	r.Members = slices.Clone(r.Members)
	return r, nil
}

// remove deletes a room from the list. The server deletes its messages
// (Server.DeleteSharedRoom).
func (b *sharedBook) remove(id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	i := slices.IndexFunc(b.rooms, func(r SharedRoom) bool { return r.ID == id })
	if i < 0 {
		return ErrNoRoom
	}
	prev := b.rooms
	b.rooms = slices.Delete(slices.Clone(b.rooms), i, i+1)
	if err := b.saveLocked(); err != nil {
		b.rooms = prev
		return err
	}
	return nil
}

// setMember adds the instance to the room or sets its agents. A hub's room
// keeps the hub shape.
func (b *sharedBook) setMember(id, instance string, agents []string) error {
	if !ids.ValidInstance(instance) || !validAgents(agents) {
		return ErrBadRoom
	}
	if agents == nil {
		agents = []string{}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	i := slices.IndexFunc(b.rooms, func(r SharedRoom) bool { return r.ID == id })
	if i < 0 {
		return ErrNoRoom
	}
	prev := b.rooms
	rooms := slices.Clone(b.rooms)
	r := rooms[i]
	r.Members = slices.Clone(r.Members)
	if j := slices.IndexFunc(r.Members, func(m SharedMember) bool { return m.Instance == instance }); j >= 0 {
		r.Members[j].Agents = slices.Clone(agents)
	} else {
		if len(r.Members) >= MaxRoomMembers {
			return ErrMemberLimit
		}
		r.Members = append(r.Members, SharedMember{Instance: instance, Agents: slices.Clone(agents)})
	}
	if r.Hub != "" && !hubShape(r.Members) {
		if len(r.Members) > MaxHubMembers {
			return ErrMemberLimit
		}
		return ErrBadRoom
	}
	rooms[i] = r
	if !bookFits(rooms) {
		return ErrBookFull
	}
	b.rooms = rooms
	if err := b.saveLocked(); err != nil {
		b.rooms = prev
		return err
	}
	return nil
}

// removeMember takes the instance out of the room.
func (b *sharedBook) removeMember(id, instance string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	i := slices.IndexFunc(b.rooms, func(r SharedRoom) bool { return r.ID == id })
	if i < 0 {
		return ErrNoRoom
	}
	j := slices.IndexFunc(b.rooms[i].Members, func(m SharedMember) bool { return m.Instance == instance })
	if j < 0 {
		return ErrNoInstance
	}
	prev := b.rooms
	rooms := slices.Clone(b.rooms)
	r := rooms[i]
	r.Members = slices.Delete(slices.Clone(r.Members), j, j+1)
	rooms[i] = r
	b.rooms = rooms
	if err := b.saveLocked(); err != nil {
		b.rooms = prev
		return err
	}
	return nil
}

// roomsOf is the rooms the instance is a member of.
func (b *sharedBook) roomsOf(instance string) []SharedRoom {
	var out []SharedRoom
	for _, r := range b.list() {
		if _, ok := r.member(instance); ok {
			out = append(out, r)
		}
	}
	return out
}
