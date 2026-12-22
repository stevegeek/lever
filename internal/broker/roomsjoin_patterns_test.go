package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/wire"
)

// withSession gives the broker the template "session", over tree, and the
// spawned agents saved holds.
func withSession(tree string, saved *AgentsState, opts ...func(*TemplateSpec)) configOpt {
	return func(c *Config) {
		c.Dispatch.Tree = tree
		// The fake runtime under the chat fixture's, as withRuntime wires it.
		rt := c.Dispatch.Runtime.(*chatRT).WorkerRuntime
		c.Dispatch.Purge, c.Dispatch.Tickets = rt.(WorkerPurger), rt.(TicketStager)
		c.Dispatch.ArchiveDir = filepath.Join(tree, "..", "archives")
		c.Dispatch.Templates = []TemplateSpec{sessionTemplate(tree, opts...)}
		c.Persistence.Agents = *saved
		c.Persistence.PersistAgents = func(as AgentsState) error { *saved = as; return nil }
	}
}

// setPhase puts agent name in the fake fleet in phase.
func (f *chatFixture) setPhase(name, phase string) {
	f.fleet.mu.Lock()
	defer f.fleet.mu.Unlock()
	l := slices.DeleteFunc(f.fleet.agents[testInstanceProject], func(a agentrt.Agent) bool { return a.Slug == name })
	f.fleet.agents[testInstanceProject] = append(l, agentrt.Agent{Slug: name, Phase: phase})
}

// putAgent records name as a session agent in state st created at at.
func (f *chatFixture) putAgent(name, st string, at time.Time) {
	r := f.b.workers
	r.mu.Lock()
	defer r.mu.Unlock()
	defer r.bump()
	r.records[name] = &AgentRecord{Name: name, Template: "session", CreatedBy: operatorActor, CreatedAt: at.UTC(), State: st, Dir: "sessions/" + name}
	r.specs[name] = spawnedSpec(r.templates["session"], *r.records[name])
}

func spawnSession(t *testing.T, b *Broker) string {
	t.Helper()
	rec := callOperator(t, b, http.MethodPost, PathOperatorAgentSpawn, `{"template":"session","task":"x"}`)
	var got SpawnResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
		t.Fatalf("spawn: %d %s", rec.Code, rec.Body)
	}
	return got.Name
}

// An agent spawned from a template join.agents lists: with no config
// change its remote/ room shows on the hub's page as a room of the agent
// and the hub's operator; a restart with it alive keeps the room and its
// record; suspended, it gets that operator's message queued; destroyed, it
// is out at once, its queued message fails, its record's spans close and
// the hub shows the room no more; a later agent of the same name reads
// nothing of before.
func TestJoinTemplateAgentOnTheHub(t *testing.T) {
	x := newJoinFx(t, JoinPolicy{Agents: []string{"template:session"}, Operators: []string{opLogin}, MaxRooms: 16})
	tree, saved := t.TempDir(), &AgentsState{}
	f := x.start(withSession(tree, saved))
	ctx := context.Background()
	hub, me := x.hub.ID(), x.a.ID()
	if ms := f.b.recRooms.patterns(hub); len(ms) != 1 || ms[0].Count != 0 {
		t.Fatalf("patterns before a spawn: %+v", ms)
	}
	name := spawnSession(t, f.b)
	room := ids.Room(me, ids.RemoteSlot(name, hub))
	agent := ids.Party{Kind: ids.KindAgent, Instance: me, Name: name}
	shown := func() bool {
		x.hb.recRooms.joinPass(ctx)
		return x.hb.roomq().May(rooms.User(opLogin), rooms.Post, joinedKey(room))
	}
	f.b.recRooms.reconcile(ctx)
	if !shown() {
		t.Fatal("the hub does not show the spawned agent's room")
	}
	raw := callOperator(t, x.hb, http.MethodGet, PathOperatorChatRooms+"?login="+opLogin, "")
	var list ChatRoomsResponse
	if json.Unmarshal(raw.Body.Bytes(), &list) != nil || !slices.ContainsFunc(list.Rooms, func(r ChatRoom) bool { return r.ID == room }) {
		t.Fatalf("the hub's rooms %s", raw.Body)
	}
	if _, ok := f.b.recRooms.set().Room(ids.Room(me, ids.RemoteSlot("worker", hub))); ok {
		t.Fatal("a worker the pattern does not match has a room")
	}
	if ms := f.b.recRooms.patterns(hub); ms[0].Count != 1 || !slices.Equal(ms[0].Agents, []string{name}) || ms[0].NoRoom != 0 {
		t.Fatalf("patterns %+v", ms)
	}

	// A restart with the agent alive.
	before, _ := f.b.recRooms.record(room)
	f = x.start(withSession(tree, saved))
	f.b.recRooms.reconcile(ctx)
	if after, err := f.b.recRooms.record(room); err != nil || after == nil || after.Rev != before.Rev {
		t.Fatalf("the restart wrote the record again: %+v %v", after, err)
	}

	// Suspended: queued.
	f.setPhase(name, agentrt.PhaseSuspended)
	f.b.roomsFeedPass(ctx)
	x.post(t, opLogin, room, "when you are back", "k1")
	f.b.roomsFeedPass(ctx)
	settle(f.b)
	if n := f.b.queue.count(name); n != 1 {
		t.Fatalf("queued for the suspended agent: %d", n)
	}

	if rec := callOperator(t, f.b, http.MethodPost, PathOperatorAgentDestroy, `{"name":"`+name+`","stop":true,"no_backup":true}`); rec.Code != http.StatusOK {
		t.Fatalf("destroy: %d %s", rec.Code, rec.Body)
	}
	if _, ok := f.b.recRooms.set().Room(room); ok {
		t.Fatal("the destroyed agent's room is still offered")
	}
	settle(f.b)
	if n := f.b.queue.count(name); n != 0 {
		t.Fatalf("still queued: %d", n)
	}
	if st := x.row(t, room, "when you are back").States[agent.String()]; st != msgstore.StateFailed {
		t.Fatalf("the queued message's state %q", st)
	}
	f.b.recRooms.reconcile(ctx)
	if rec, err := f.b.recRooms.record(room); err != nil || rec == nil || rec.PartyOpen(agent) || slices.Contains(rec.OpenInstances(), hub) {
		t.Fatalf("the record after the destroy: %+v %v", rec, err)
	}
	if shown() {
		t.Fatal("the hub still shows the destroyed agent's room")
	}

	// The name again (the registry never draws one twice, and a destroyed
	// one stays revoked; forced here).
	f.b.mu.Lock()
	delete(f.b.revoked, name)
	f.b.mu.Unlock()
	f.putAgent(name, AgentActive, time.Now())
	f.b.recRooms.reconcile(ctx)
	if !shown() {
		t.Fatal("the later agent has no room")
	}
	if h, _ := historyAs(t, f.b, name, wire.ChatHistoryRequest{Room: room}); len(h.Messages) != 0 {
		t.Fatalf("the later agent reads the earlier one's room: %+v", h.Messages)
	}
	f.b.roomsFeedPass(ctx)
	settle(f.b)
	if n := f.b.queue.count(name); n != 0 {
		t.Fatalf("the later agent got the earlier one's message: %d", n)
	}
}

// In a room the hub makes with a spawned agent, the agent takes part while
// it lives: destroyed or sealed it is out before any pass, and a later
// agent of that name is not in it by the earlier one's span. "*" lists the
// config workers and the manager too.
func TestJoinPatternInTheHubsRoom(t *testing.T) {
	x := newJoinFx(t, JoinPolicy{Agents: []string{"*"}, Operators: []string{opLogin}, MaxRooms: 16})
	f := x.start(withSession(t.TempDir(), &AgentsState{}))
	ctx := context.Background()
	f.putAgent("s-aaaaaa", AgentActive, time.Now())
	raw, _ := json.Marshal(RoomCreateRequest{Login: opLogin, Name: "joint", Shared: []RoomInstance{{Instance: x.a.ID(), Agents: []string{"s-aaaaaa", "worker"}}}})
	rec := callOperator(t, x.hb, http.MethodPost, PathOperatorRoomsCreate, string(raw))
	var cr ChatRoom
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &cr) != nil {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	key := joinedKey(cr.ID)
	in := func(a string) bool { return f.b.roomq().May(rooms.Agent(a), rooms.Read, key) }
	f.b.recRooms.joinPass(ctx)
	if !in("s-aaaaaa") || !in("worker") || in("scratch") {
		t.Fatalf("members: spawned %v, worker %v, scratch (not in the record) %v", in("s-aaaaaa"), in("worker"), in("scratch"))
	}
	f.putAgent("s-aaaaaa", AgentDestroying, time.Now())
	if in("s-aaaaaa") || !in("worker") {
		t.Fatal("a destroyed agent is in the room until the next pass, or took the worker with it")
	}
	f.putAgent("s-aaaaaa", AgentActive, time.Now())
	if in("s-aaaaaa") {
		t.Fatal("a later agent of the name is in the room before a pass")
	}
	f.b.recRooms.joinPass(ctx)
	if in("s-aaaaaa") || !in("worker") {
		t.Fatal("a later agent of the name joined by the earlier one's span")
	}
	for _, a := range []string{"assistant", "worker", "scratch", "s-aaaaaa"} {
		if !f.b.recRooms.set().Joins(x.hub.ID(), a) {
			t.Errorf("* does not list %s", a)
		}
	}
}

// A hub whose key is not known yet, or a chat server that does not answer,
// stops no spawn: the remote/ room is a failure tried again later.
func TestJoinPatternSpawnWithoutTheHub(t *testing.T) {
	x := newJoinFx(t, JoinPolicy{Agents: []string{"template:session"}, Operators: []string{opLogin}, MaxRooms: 16})
	f := x.start(withSession(t.TempDir(), &AgentsState{}), func(c *Config) {
		c.Chat.Records.Pins = nil
		c.Chat.Records.Fingerprints = map[string]string{x.hub.ID(): identity.Fingerprint(x.hub.ID(), x.hub.PublicKey())}
	})
	name := spawnSession(t, f.b)
	room := ids.Room(x.a.ID(), ids.RemoteSlot(name, x.hub.ID()))
	if !slices.ContainsFunc(f.b.FailedRooms(), func(r RecordFailure) bool { return r.ID == room }) {
		t.Fatalf("failures %+v", f.b.FailedRooms())
	}
	if ms := f.b.recRooms.patterns(x.hub.ID()); len(ms) != 1 || ms[0].Count != 1 || ms[0].NoRoom != 1 {
		t.Fatalf("patterns %+v", ms)
	}
	// A room with a live record still fails closed.
	r := f.b.recRooms
	bad := []roomFailure{{ID: room, Err: errors.New("x")}}
	if got := r.failuresFor(rooms.Agent(name), bad); len(got) != 0 {
		t.Fatalf("a room with no record: %+v", got)
	}
	r.wrote(&identity.Record{ID: room, Rev: 1})
	if got := r.failuresFor(rooms.Agent(name), bad); len(got) != 1 {
		t.Fatal("a failed room with a live record was let pass")
	}
}

// The remote/ rooms made for spawned agents are bounded: with one
// instance, and by the tombstones kept. A config agent's room is made
// whatever the bounds, and a live room is never taken away.
func TestJoinPatternRoomsBounded(t *testing.T) {
	f := newSfx(t)
	c := f.setConfig()
	c.Remote[0].Agents = []string{"dev", "template:job"}
	reg := standingReg{}
	for i := range maxRemotePerInstance + 8 {
		reg[fmt.Sprintf("j-%03d", i)] = rooms.Spawned{Template: "job"}
	}
	rs := f.roomSet(t, c)
	var err error
	if rs.standing, err = rooms.Standing(c, reg); err != nil {
		t.Fatal(err)
	}
	if log := f.reconcile(t, rs, rcT0); len(log) != maxRemotePerInstance { // the config agent's included
		t.Fatalf("%d records written", len(log))
	}
	if f.rec(t, ids.RemoteSlot("dev", f.peer.ID())) == nil {
		t.Fatal("the config agent's room was not made")
	}
	if log := f.reconcile(t, rs, rcAt(time.Minute)); len(log) != 0 {
		t.Fatalf("a second pass wrote %v", log)
	}
	// With the tombstones at the bound: none for a spawned agent.
	own := map[string]*identity.Record{}
	for i := range maxTombstonesForSpawned {
		id := ids.Room(f.me.ID(), ids.PageSlot(fmt.Sprintf("%032x", i)))
		own[id] = &identity.Record{ID: id, Deleted: true}
	}
	changes, failed := planReconcile(rs.standing, own, nil, reconcileArgs{Write: f.write(rcT0)})
	if len(failed) != 0 || len(changes) != 1 || changes[0].ID != f.id(ids.RemoteSlot("dev", f.peer.ID())) {
		t.Fatalf("at the tombstone bound: %d changes %v", len(changes), failed)
	}
}

// standingReg is a fixed registry of spawned agents.
type standingReg map[string]rooms.Spawned

func (r standingReg) Spawned(n string) (rooms.Spawned, bool) { s, ok := r[n]; return s, ok }
func (r standingReg) Names() []string {
	var out []string
	for n := range r {
		out = append(out, n)
	}
	return out
}

// Rooms this instance has left (the remote/ rooms of another instance's
// destroyed agents, which that instance keeps) take no place of its live
// ones.
func TestJoinPassLeftRoomsTakeNoPlace(t *testing.T) {
	hub, me := newInstanceKey(t), newInstanceKey(t)
	recs := newFakeRecs()
	f := recBroker(t, filepath.Join(t.TempDir(), "chat-records"), recs, nil, func(c *Config) {
		c.Chat.Identity = me
		c.Chat.Records.Pins = []identity.Pin{hub.Pin()}
		c.Chat.Records.Joins = map[string]JoinPolicy{hub.ID(): {Agents: []string{"worker"}, MaxRooms: 4}}
	})
	f.halt()
	at := signedNow(time.Now().Add(-time.Hour))
	keys := func(id *identity.Identity) []identity.KeySpan {
		return []identity.KeySpan{{Key: id.PublicKey(), Span: identity.Span{Since: at}}}
	}
	var all []string
	for i := range maxJoinedPerOwner + 1 {
		all = append(all, ids.Room(hub.ID(), ids.PageSlot(fmt.Sprintf("%032x", i))))
	}
	slices.Sort(all)
	for i, id := range all {
		raw := hubRoom(t, hub, id, 1, at, at, keys(hub), me.ID(), keys(me))
		if i < maxJoinedPerOwner {
			r, err := identity.ParseRecord(raw)
			if err != nil {
				t.Fatal(err)
			}
			end := at.Add(time.Minute)
			for j := range r.Members {
				m := &r.Members[j]
				if m.Instance != me.ID() {
					continue
				}
				m.Until, m.Keys[0].Until = end, end
				for k := range m.Agents {
					m.Agents[k].Until = end
				}
			}
			r.Rev, r.Time, r.Sig = 2, end, nil
			if raw, err = hub.SignRoom(*r); err != nil {
				t.Fatal(err)
			}
		}
		putRaw(t, recs, raw)
	}
	f.b.recRooms.joinPass(context.Background())
	f.b.recRooms.joinPass(context.Background()) // past the fetch budget of one
	if !f.b.roomq().May(rooms.Agent("worker"), rooms.Read, joinedKey(all[maxJoinedPerOwner])) {
		t.Fatalf("the live room is not joined: %+v", f.b.JoinedRooms())
	}
}
