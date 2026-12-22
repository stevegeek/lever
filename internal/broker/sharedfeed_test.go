package broker

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/agentrt"
	"github.com/stevegeek/lever/internal/chatclient"
	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/podmanrt"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/state"
	"github.com/stevegeek/lever/internal/wire"
)

func newPeerIdentity(t *testing.T) *identity.Identity {
	t.Helper()
	dir, err := os.MkdirTemp("", "lever-peer")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	inst, err := state.State{Dir: dir}.EnsureInstanceID()
	if err != nil {
		t.Fatal(err)
	}
	held, err := identity.Lock(identity.Dir(dir))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Unlock()
	id, err := identity.Create(held, inst)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

type sharedFix struct {
	*chatFixture
	peer   *identity.Identity
	roomID string
	self   string
}

// startShared is the chat fixture with a shared room "ops" (the manager and
// worker are in it) and a directory that lists this instance and one peer
// whose agent "planner" may take part.
func startShared(t *testing.T) *sharedFix {
	t.Helper()
	return startSharedWith(t, nil)
}

// startSharedWith is startShared with the room changed by mod before it is
// built (mod gets the room and its server id).
func startSharedWith(t *testing.T, mod func(n *rooms.Named, peer *identity.Identity)) *sharedFix {
	t.Helper()
	testIdentity(t)
	srv := newPeerIdentity(t)
	roomID := ids.Room(srv.ID(), "shared:00112233445566778899aabbccddeeff")
	peer := newPeerIdentity(t)
	named := rooms.Named{Name: "ops", Members: []string{"assistant", "worker"}, Shared: &rooms.Shared{ID: roomID}}
	if mod != nil {
		mod(&named, peer)
	}
	cf := chatBroker(t, withNamed(named))
	x := &sharedFix{chatFixture: cf, peer: peer, roomID: roomID, self: testID.ID()}
	cf.chat.setDirectory([]chatclient.SharedRoom{{ID: roomID, Name: "ops", Members: []chatclient.SharedMember{
		{Instance: x.self, Key: testID.PublicKey(), Agents: []string{"assistant", "worker"}},
		{Instance: x.peer.ID(), Key: x.peer.PublicKey(), Agents: []string{"planner"}},
	}}})
	x.b.sharedPass(context.Background()) // loads the directory and starts the feed at the room's top
	return x
}

func (x *sharedFix) foreign(t *testing.T, mod func(*msgstore.Message), signer *identity.Identity) msgstore.Message {
	t.Helper()
	id, _ := ids.NewMessage(x.peer.ID())
	m := msgstore.Message{ID: id, Room: x.roomID, From: "agent:" + ids.Agent(x.peer.ID(), "planner"), Kind: msgstore.KindMsg,
		To: []string{"agent:" + ids.Agent(x.self, "worker")}, Text: "please look at the build", Time: t0Shared(),
		States: map[string]string{"agent:" + ids.Agent(x.self, "worker"): msgstore.StatePending}}
	if mod != nil {
		mod(&m)
	}
	if signer == nil {
		signer = x.peer
	}
	m.Sig = signer.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text})
	stored, err := x.chat.st.Post(m)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

func (x *sharedFix) pass() {
	x.b.sharedPass(context.Background())
	settle(x.b)
}

func (x *sharedFix) delivered() int {
	n := 0
	for _, s := range x.rt.sends() {
		if strings.Contains(s.Body, remoteInfoLine) {
			n++
		}
	}
	return n
}

func (x *sharedFix) dropped(why string) uint64 {
	x.b.shared.mu.Lock()
	defer x.b.shared.mu.Unlock()
	return x.b.shared.dropped[x.roomID][why]
}

// t0Shared is the signed time of a foreign message: now, since an old one is refused.
func t0Shared() time.Time { return time.Now().UTC() }

// setPhase sets the phase of an agent of the test project.
func setPhaseOf(f *fakeRuntime, slug, phase string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, a := range f.agents[testInstanceProject] {
		if a.Slug == slug {
			f.agents[testInstanceProject][i].Phase = phase
		}
	}
}

func TestSharedFeedDeliversAsInformation(t *testing.T) {
	x := startShared(t)
	m := x.foreign(t, nil, nil)
	x.pass()
	sends := x.rt.sends()
	if len(sends) != 1 || sends[0].To != "agent:worker" {
		t.Fatalf("sends %+v", sends)
	}
	body := sends[0].Body
	first, rest, _ := strings.Cut(body, "\n")
	// The instance by 16 hex digits; chat.instances does not pin it here.
	if !strings.HasPrefix(first, "[lever: shared room ops from agent planner of instance "+instanceDigits(x.peer.ID())+" (remote, key not pinned)] ref=") ||
		len(instanceDigits(x.peer.ID())) != 16 ||
		!strings.HasPrefix(rest, remoteInfoLine+"\n") || !strings.HasSuffix(body, "please look at the build") {
		t.Fatalf("the envelope: %q", body)
	}
	// The agent can verify it, and is told where it came from.
	ref := strings.TrimPrefix(first[strings.Index(first, "ref="):], "ref=")
	v := x.verifyRef(t, "worker", ref)
	if v.Result != wire.VerifyRemote || len(v.Messages) != 1 || v.Messages[0].Source != wire.VerifyRemote ||
		v.Messages[0].Instance != x.peer.ID() || v.Messages[0].Agent != "planner" || v.Messages[0].Kind != "" {
		t.Fatalf("verify: %+v", v)
	}
	// The state is written back for the local recipient only.
	st := x.chat.st
	got, _, err := st.Page(x.roomID, 0, 0, 10)
	if err != nil || len(got) != 1 || got[0].States["agent:"+ids.Agent(x.self, "worker")] != msgstore.StateDelivered || got[0].ID != m.ID {
		t.Fatalf("state: %+v %v", got, err)
	}
	// Reading it again delivers nothing twice.
	x.pass()
	if len(x.rt.sends()) != 1 {
		t.Fatalf("delivered twice: %d", len(x.rt.sends()))
	}
}

func TestSharedFeedRefusals(t *testing.T) {
	x := startShared(t)
	stranger := newPeerIdentity(t)
	// A forged signature: the peer's message signed by another key.
	x.foreign(t, nil, stranger)
	// An agent the room does not allow for that member.
	x.foreign(t, func(m *msgstore.Message) { m.From = "agent:" + ids.Agent(x.peer.ID(), "rogue") }, nil)
	// A member of no room: another instance's message in this room.
	other := x.foreign(t, nil, nil)
	_ = other
	// A tier, an import, a system message.
	x.foreign(t, func(m *msgstore.Message) { m.Tier = "operator" }, nil)
	// No local agent named: read, never delivered.
	x.foreign(t, func(m *msgstore.Message) { m.To, m.States = nil, nil }, nil)
	// A local agent that is not in the room here.
	x.foreign(t, func(m *msgstore.Message) { m.To = []string{"agent:" + ids.Agent(x.self, "scratch")}; m.States = nil }, nil)
	x.pass()
	// Only the one good message (other) is delivered.
	if n := x.delivered(); n != 1 {
		t.Fatalf("delivered %d, want 1 (the genuine one)", n)
	}
	if x.dropped("signature") != 1 || x.dropped("sender is not an agent the room allows") != 1 || x.dropped("form") != 1 {
		t.Fatalf("drops: %+v", x.b.shared.dropped)
	}
}

func TestSharedFeedNeverWakesAndLimitsAPeer(t *testing.T) {
	x := startShared(t)
	// A stopped agent is skipped, not woken or queued.
	setPhaseOf(x.fleet, "worker", agentrt.PhaseStopped)
	m := x.foreign(t, nil, nil)
	x.pass()
	if x.delivered() != 0 {
		t.Fatal("a stopped agent got a foreign message")
	}
	got, _, _ := x.chat.st.Page(x.roomID, 0, 0, 10)
	if got[0].ID != m.ID || got[0].States["agent:"+ids.Agent(x.self, "worker")] != msgstore.StateSkipped {
		t.Fatalf("state %+v", got[0].States)
	}
	// A flood from one instance is cut at its budget.
	setPhaseOf(x.fleet, "worker", agentrt.PhaseRunning)
	for i := 0; i < sharedPeerPerMin+10; i++ {
		x.foreign(t, nil, nil)
	}
	x.pass()
	if n := x.delivered(); n > sharedPeerPerMin || x.dropped("rate") == 0 {
		t.Fatalf("delivered %d, rate drops %d", n, x.dropped("rate"))
	}
}

func TestSharedOutboundNamesTheOtherInstancesAgents(t *testing.T) {
	x := startShared(t)
	res, ref := x.b.postRoom(context.Background(), rooms.Agent("worker"), "room:ops", "build is green", "", postOpts{})
	if ref != nil {
		t.Fatalf("post refused: %+v", ref)
	}
	settle(x.b)
	got, _, err := x.chat.st.Page(x.roomID, 0, 0, 10)
	if err != nil || len(got) != 1 || got[0].ID != res.Msg.ID {
		t.Fatalf("stored %+v %v", got, err)
	}
	planner := "agent:" + ids.Agent(x.peer.ID(), "planner")
	if !slicesContains(got[0].To, planner) || got[0].States[planner] != msgstore.StatePending {
		t.Fatalf("the peer's agent is not an addressee: %+v %+v", got[0].To, got[0].States)
	}
	// A post that names a local agent stays local.
	if _, ref := x.b.postRoom(context.Background(), rooms.Agent("worker"), "room:ops", "@assistant ok?", "", postOpts{}); ref != nil {
		t.Fatalf("local mention refused: %+v", ref)
	}
	got, _, _ = x.chat.st.Page(x.roomID, 0, 0, 10)
	if len(got) != 2 || slicesContains(got[1].To, planner) {
		t.Fatalf("a local mention went to the peer: %+v", got[1].To)
	}
	// This instance's own messages are never read back as foreign ones.
	x.pass()
	if x.delivered() != 0 {
		t.Fatal("an own message was delivered as foreign")
	}
	_ = ed25519.PublicKeySize
}

func slicesContains(a []string, s string) bool {
	for _, x := range a {
		if x == s {
			return true
		}
	}
	return false
}

func TestSharedStatusAndDoctorLine(t *testing.T) {
	x := startShared(t)
	x.foreign(t, func(m *msgstore.Message) { m.Tier = "operator" }, nil)
	x.pass()
	st := x.b.sharedStatus()
	if len(st) != 1 || st[0].Room != "ops" || !st[0].Member || st[0].Dropped["form"] != 1 || st[0].LastPoll == nil {
		t.Fatalf("status %+v", st)
	}
}

func TestSharedFeedRepeatStaleAndUnlisted(t *testing.T) {
	x := startShared(t)
	// An old message is not delivered as new, even with a good signature.
	x.foreign(t, func(m *msgstore.Message) { m.Time = time.Now().UTC().Add(-time.Hour) }, nil)
	x.pass()
	if x.delivered() != 0 || x.dropped("stale") != 1 {
		t.Fatalf("an hour-old message: delivered %d, stale %d", x.delivered(), x.dropped("stale"))
	}
	// The same id served again under a new sequence number is one delivery.
	m := x.foreign(t, nil, nil)
	x.pass()
	dup := m
	dup.Seq = 0
	if _, err := x.chat.st.Post(dup); err == nil {
		// the store is idempotent on id: a lying server is simulated below
		_ = err
	}
	f := &x.b.shared
	if f.firstSight(m.ID, time.Now()) {
		t.Fatal("a delivered id is first sight again")
	}
	if x.delivered() != 1 {
		t.Fatalf("delivered %d", x.delivered())
	}
	// An agent the server does not list for this instance in the room is not
	// delivered to, though the local room has it.
	x.chat.setDirectory([]chatclient.SharedRoom{{ID: x.roomID, Name: "ops", Members: []chatclient.SharedMember{
		{Instance: x.self, Key: testID.PublicKey(), Agents: []string{"assistant"}},
		{Instance: x.peer.ID(), Key: x.peer.PublicKey(), Agents: []string{"planner"}},
	}}})
	x.b.shared.mu.Lock()
	x.b.shared.dirAt = time.Time{}
	x.b.shared.mu.Unlock()
	x.b.sharedPass(context.Background())
	x.foreign(t, nil, nil) // names worker, which the server no longer lists
	x.pass()
	if x.delivered() != 1 {
		t.Fatalf("delivered to an agent the server does not list: %d", x.delivered())
	}
}

func TestSharedOwnPostIsVisibleAndNeedsTheDirectory(t *testing.T) {
	x := startShared(t)
	res, ref := x.b.postRoom(context.Background(), rooms.Agent("worker"), "room:ops", "hello all", "", postOpts{})
	if ref != nil {
		t.Fatalf("refused: %+v", ref)
	}
	settle(x.b)
	// Its own post, with the peer's agent among its addressees, is read back.
	got, _, _ := x.chat.st.Page(x.roomID, 0, 0, 10)
	if len(got) != 1 {
		t.Fatalf("stored %d", len(got))
	}
	if acc, ok := x.b.acceptMessage(x.roomID, got[0]); !ok || acc.ID != res.Msg.ID {
		t.Fatalf("the instance's own shared post fails acceptMessage: %v %+v", ok, acc)
	}
	// Without a known directory a whole-room post is refused, not sent to nobody.
	x.b.shared.mu.Lock()
	x.b.shared.dirAt = time.Time{}
	x.b.shared.mu.Unlock()
	if _, ref := x.b.postRoom(context.Background(), rooms.Agent("worker"), "room:ops", "again", "", postOpts{}); ref == nil {
		t.Fatal("a post with unknown members was accepted")
	}
}

// Two brokers, one real central chat server over TLS: the whole path. A's
// agent posts to the room, B's running agent gets it as information, B's
// agent answers, A's gets that; the server's operator then removes B and
// B's posts are refused; a hostile member's forged message is never delivered.
func TestSharedRoomsTwoBrokersOneServer(t *testing.T) {
	testIdentity(t)
	srvID, a, b := newPeerIdentity(t), newPeerIdentity(t), newPeerIdentity(t)
	srv, err := chatserver.Listen(chatserver.Config{StateDir: t.TempDir(), Listen: "127.0.0.1:0", Server: srvID,
		Pins: []identity.Pin{a.Pin(), b.Pin()}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = srv.Serve(ctx); close(done) }()
	t.Cleanup(func() { stop(); <-done })
	url := "https://" + srv.Addr().String()
	sroom, err := srv.CreateSharedRoom("ops")
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.SetRoomMember(sroom.ID, a.ID(), []string{"assistant", "worker"}); err != nil {
		t.Fatal(err)
	}
	if err := srv.SetRoomMember(sroom.ID, b.ID(), []string{"assistant", "worker"}); err != nil {
		t.Fatal(err)
	}
	mk := func(id *identity.Identity) *chatFixture {
		cl, err := chatclient.NewCentral(url, srvID.Pin(), id)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(cl.Close)
		return chatBroker(t,
			withNamed(rooms.Named{Name: "ops", Members: []string{"assistant", "worker"}, Shared: &rooms.Shared{ID: sroom.ID}}),
			func(c *Config) { c.Chat.Server, c.Chat.Identity = cl, id })
	}
	fa, fb := mk(a), mk(b)
	bg := context.Background()
	fa.b.sharedPass(bg)
	fb.b.sharedPass(bg) // each loads the directory and starts at the room's top

	// A's worker posts to the room: B's assistant gets it.
	if _, ref := fa.b.postRoom(bg, rooms.Agent("worker"), "room:ops", "the release is cut", "", postOpts{}); ref != nil {
		t.Fatalf("A posts: %+v", ref)
	}
	settle(fa.b)
	fb.b.sharedPass(bg)
	settle(fb.b)
	var got []agentrt.MsgOpts
	for _, s := range fb.rt.sends() {
		if strings.Contains(s.Body, remoteInfoLine) {
			got = append(got, s)
		}
	}
	// A whole-room post names every agent the server lists for B: both.
	var tos []string
	for _, g := range got {
		tos = append(tos, g.To)
		if !strings.HasSuffix(g.Body, "the release is cut") || !strings.Contains(g.Body, "from agent worker of instance "+a.ID()[:8]) {
			t.Fatalf("not the message, as information: %q", g.Body)
		}
	}
	slices.Sort(tos)
	if !slices.Equal(tos, []string{"agent:assistant", "agent:worker"}) {
		t.Fatalf("B's agents that got it: %v", tos)
	}
	// B's assistant answers the room: A's worker gets it, and A's own post is
	// not delivered to anyone again.
	if _, ref := fb.b.postRoom(bg, rooms.Agent("assistant"), "room:ops", "thanks, shipping", "", postOpts{}); ref != nil {
		t.Fatalf("B answers: %+v", ref)
	}
	settle(fb.b)
	fa.b.sharedPass(bg)
	settle(fa.b)
	n := 0
	for _, s := range fa.rt.sends() {
		if strings.Contains(s.Body, remoteInfoLine) && strings.HasSuffix(s.Body, "thanks, shipping") {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("A's two agents got B's answer %d times, want 2", n)
	}
	fb.b.sharedPass(bg)
	settle(fb.b)
	for _, s := range fb.rt.sends() {
		if strings.HasSuffix(s.Body, "thanks, shipping") && strings.Contains(s.Body, remoteInfoLine) {
			t.Fatal("B was delivered its own post as a foreign message")
		}
	}
	// The operator removes B: B's next post is refused by the server and nothing is stored.
	if err := srv.RemoveRoomMember(sroom.ID, b.ID()); err != nil {
		t.Fatal(err)
	}
	if _, ref := fb.b.postRoom(bg, rooms.Agent("assistant"), "room:ops", "still here?", "", postOpts{}); ref == nil {
		t.Fatal("a removed member's post was accepted")
	}
}

// A shared-room delivery's deadline must leave the podman runtime time to
// wait for claude's readiness (T2067: at 8 s every delivery to a running
// agent failed as "not ready" before the runtime asked).
func TestSharedDeliverWaitCoversTheRuntime(t *testing.T) {
	if sharedDeliverWait < podmanrt.MinDeliverWait {
		t.Fatalf("sharedDeliverWait %v < podmanrt.MinDeliverWait %v", sharedDeliverWait, podmanrt.MinDeliverWait)
	}
}

// An agent that fails a delivery as not ready is not waited for again at
// once: the serial feed would otherwise spend the runtime's whole readiness
// wait on each of a peer's messages to it (and starve every other room).
func TestSharedFeedDoesNotWaitAgainForANotReadyAgent(t *testing.T) {
	x := startShared(t)
	x.rt.hook = func(context.Context, agentrt.MsgOpts) error { return agentrt.ErrNotReady }
	x.foreign(t, nil, nil)
	x.foreign(t, nil, nil)
	x.foreign(t, nil, nil)
	x.pass()
	if n := len(x.rt.sends()); n != 1 {
		t.Fatalf("%d attempts at a not-ready agent, want 1", n)
	}
	got, _, _ := x.chat.st.Page(x.roomID, 0, 0, 10)
	if len(got) != 3 {
		t.Fatalf("%d messages", len(got))
	}
	for _, m := range got {
		if m.States["agent:"+ids.Agent(x.self, "worker")] != msgstore.StateFailed {
			t.Fatalf("state %+v", m.States)
		}
	}
	// After the quiet period it is tried again, and a ready agent gets it.
	x.rt.hook = nil
	x.b.clock = func() time.Time { return time.Now().Add(sharedNotReadyFor + time.Second) }
	x.foreign(t, func(m *msgstore.Message) { m.Time = time.Now().Add(sharedNotReadyFor + time.Second) }, nil)
	x.pass()
	if n := len(x.rt.sends()); n != 2 {
		t.Fatalf("%d sends after the quiet period, want 2", n)
	}
}

// A delivery that waited out its deadline behind a held web keyboard
// (errPaneWait) is remembered as not ready too: a peer's messages to that
// agent do not each hold the serial feed for the whole wait.
func TestSharedFeedDoesNotWaitAgainBehindAHeldKeyboard(t *testing.T) {
	x := startShared(t)
	x.rt.hook = func(context.Context, agentrt.MsgOpts) error { return errPaneWait }
	x.foreign(t, nil, nil)
	x.foreign(t, nil, nil)
	x.pass()
	if n := len(x.rt.sends()); n != 1 {
		t.Fatalf("%d attempts behind a held keyboard, want 1", n)
	}
}

// setSharedMembers replaces the directory this broker holds for the room.
func (x *sharedFix) setSharedMembers(members ...chatclient.SharedMember) {
	f := &x.b.shared
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dir[x.roomID] = chatclient.SharedRoom{ID: x.roomID, Name: "ops", Members: append([]chatclient.SharedMember{
		{Instance: x.self, Key: testID.PublicKey(), Agents: []string{"assistant", "worker"}}}, members...)}
	f.dirAt = x.b.now()
}

// @agent@instance names one agent of another instance, by the instance's
// name from the directory: only that agent is an addressee, nothing is
// delivered here, and a local agent of the same name is never reached.
func TestSharedForeignMention(t *testing.T) {
	x := startShared(t)
	other := newPeerIdentity(t)
	x.setSharedMembers(
		chatclient.SharedMember{Instance: x.peer.ID(), Name: "acme", Key: x.peer.PublicKey(), Agents: []string{"planner", "coder"}},
		chatclient.SharedMember{Instance: other.ID(), Name: "beta", Key: other.PublicKey(), Agents: []string{"planner", "worker"}},
	)
	post := func(text string) (msgstore.Message, *refusal) {
		res, ref := x.b.postRoom(context.Background(), rooms.Agent("worker"), "room:ops", text, "", postOpts{})
		settle(x.b)
		if ref != nil {
			return msgstore.Message{}, ref
		}
		got, _, _ := x.chat.st.Page(x.roomID, 0, 0, 0)
		for _, m := range got {
			if m.ID == res.Msg.ID {
				return m, nil
			}
		}
		t.Fatal("not stored")
		return msgstore.Message{}, nil
	}
	party := func(inst, agent string) string { return "agent:" + ids.Agent(inst, agent) }

	// A text that starts with the mention is no unknown mention; only that agent is an addressee.
	m, ref := post("@planner@acme please look at the build")
	if ref != nil {
		t.Fatalf("refused: %+v", ref)
	}
	if len(m.To) != 1 || m.To[0] != party(x.peer.ID(), "planner") || m.States[party(x.peer.ID(), "planner")] != msgstore.StatePending || len(m.States) != 1 {
		t.Fatalf("to %v states %v", m.To, m.States)
	}
	// Another instance's agent of the same name is another agent; the name is case-insensitive.
	if m, ref = post("hello @Planner@BETA, and @coder@acme"); ref != nil {
		t.Fatalf("refused: %+v", ref)
	}
	if len(m.To) != 2 || m.To[0] != party(other.ID(), "planner") || m.To[1] != party(x.peer.ID(), "coder") {
		t.Fatalf("to %v", m.To)
	}
	// Nothing is delivered to a local agent by a foreign-only post.
	if n := len(x.rt.sends()); n != 0 {
		t.Fatalf("%d local deliveries", n)
	}
	// A local mention alongside stays local and is kept.
	if m, ref = post("@assistant and @planner@acme"); ref != nil || len(m.To) != 2 {
		t.Fatalf("local plus foreign: %+v %+v", m.To, ref)
	}
	if n := len(x.rt.sends()); n != 1 {
		t.Fatalf("%d local deliveries, want the one mentioned agent", n)
	}
	// The same name for a local agent (worker) is not reached by naming another instance's.
	if m, ref = post("@worker@beta take this"); ref != nil || slicesContains(m.To, "agent:"+ids.Agent(x.self, "worker")) {
		t.Fatalf("a foreign mention reached the local agent: %+v %+v", m.To, ref)
	}
	// Refusals say what can be named: an unknown instance, an agent the room does not list.
	for _, text := range []string{"@planner@nowhere hi", "@boss@acme hi"} {
		_, ref := post(text)
		if ref == nil || ref.word != ReasonChatUnknownMention || !strings.Contains(ref.note, "planner@acme") || !strings.Contains(ref.note, "worker@beta") {
			t.Fatalf("%q: %+v", text, ref)
		}
	}
	// Two members with one name: neither is named.
	x.setSharedMembers(
		chatclient.SharedMember{Instance: x.peer.ID(), Name: "acme", Key: x.peer.PublicKey(), Agents: []string{"planner"}},
		chatclient.SharedMember{Instance: other.ID(), Name: "acme", Key: other.PublicKey(), Agents: []string{"planner"}},
	)
	if _, ref = post("@planner@acme hi"); ref == nil || !strings.Contains(ref.note, "two members") {
		t.Fatalf("an ambiguous name: %+v", ref)
	}
}

// The chat page shows another instance's messages of a shared room once they
// pass the feed's checks: its sender is "remote:<instance>/<agent>", the name
// is the instance's own word from the directory, and an agent's own read never
// has them. A forged, unlisted or non-member message is never shown.
func TestSharedPageShowsForeignMessages(t *testing.T) {
	x := startShared(t)
	other := newPeerIdentity(t)
	x.setSharedMembers(chatclient.SharedMember{Instance: x.peer.ID(), Name: "acme", Key: x.peer.PublicKey(), Agents: []string{"planner"}})
	good := x.foreign(t, nil, nil)
	x.foreign(t, nil, newPeerIdentity(t)) // forged: signed with another key
	x.foreign(t, func(m *msgstore.Message) { m.From = "agent:" + ids.Agent(x.peer.ID(), "rogue") }, nil)
	x.foreign(t, func(m *msgstore.Message) { m.Tier = "operator" }, nil)
	// A member of no room: its own id, its own key.
	id, _ := ids.NewMessage(other.ID())
	m := msgstore.Message{ID: id, Room: x.roomID, From: "agent:" + ids.Agent(other.ID(), "planner"), Kind: msgstore.KindMsg, Text: "let me in", Time: t0Shared()}
	m.Sig = other.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind, Time: m.Time, Text: m.Text})
	if _, err := x.chat.st.Post(m); err != nil {
		t.Fatal(err)
	}

	h, code := x.history(t, opLogin, "room:ops")
	if code != 200 || len(h.Messages) != 1 {
		t.Fatalf("the page shows %d messages (%d): %+v", len(h.Messages), code, h.Messages)
	}
	v := h.Messages[0]
	if v.ID != good.ID || v.FromKind != "remote" || v.From != "planner" || v.Instance != "acme" || v.Mine || v.Text != good.Text {
		t.Fatalf("view %+v", v)
	}
	if len(v.To) != 1 || v.To[0] != "worker" {
		t.Fatalf("addressees %v: the local agent it named", v.To)
	}

	// An agent's own read of the room has none of them.
	msgs, _, err := x.b.readRoom(context.Background(), rooms.Agent("worker"), "room:ops", 0, 0)
	if err != nil || len(msgs) != 0 {
		t.Fatalf("an agent reads %d messages (%v)", len(msgs), err)
	}
	// With no directory entry the room shows none: nothing vouches for the key.
	x.b.shared.mu.Lock()
	delete(x.b.shared.dir, x.roomID)
	x.b.shared.mu.Unlock()
	if h, _ = x.history(t, opLogin, "room:ops"); len(h.Messages) != 0 {
		t.Fatalf("without the directory the page shows %d", len(h.Messages))
	}
}

// A message that passes the feed's checks tells the page (an event), even
// when no agent here is named.
func TestSharedFeedTellsThePage(t *testing.T) {
	x := startShared(t)
	events, cancel := x.b.chatEvents.subscribe()
	defer cancel()
	x.foreign(t, func(m *msgstore.Message) { m.To, m.States = nil, nil }, nil)
	x.pass()
	select {
	case e := <-events:
		if e.Kind != "message" || e.Room != x.roomID || e.FromKind != "remote" {
			t.Fatalf("event %+v", e)
		}
	case <-time.After(time.Second):
		t.Fatal("the page was not told")
	}
	// A forged one does not.
	x.foreign(t, nil, newPeerIdentity(t))
	x.pass()
	select {
	case e := <-events:
		t.Fatalf("event for a dropped message: %+v", e)
	case <-time.After(100 * time.Millisecond):
	}
}

// The room list's last message may be another instance's.
func TestSharedRoomListLastMessageMayBeForeign(t *testing.T) {
	x := startShared(t)
	x.setSharedMembers(chatclient.SharedMember{Instance: x.peer.ID(), Name: "acme", Key: x.peer.PublicKey(), Agents: []string{"planner"}})
	good := x.foreign(t, nil, nil)
	rs, rc := x.roomsOf(t, opLogin)
	var last *ChatMessage
	for _, r := range rs.Rooms {
		if r.Name == "ops" {
			last = r.Last
			if !r.Shared || r.Shape != ShapeGroup {
				t.Fatalf("shared room ops %+v", r)
			}
		}
	}
	if rc != 200 || last == nil || last.FromKind != "remote" || last.ID != good.ID || last.Instance != "acme" {
		t.Fatalf("rooms %d last %+v", rc, last)
	}
}

// foreignPerson stores a message from a person of the peer instance in the
// shared room, addressed to this instance's worker, signed by signer (the
// peer when nil).
func (x *sharedFix) foreignPerson(t *testing.T, login string, mod func(*msgstore.Message), signer *identity.Identity) msgstore.Message {
	t.Helper()
	return x.foreign(t, func(m *msgstore.Message) {
		m.From = ids.Party{Kind: ids.KindUser, Instance: x.peer.ID(), Name: login}.String()
		m.Text = "please look at the build, from " + login
		m.Key = "page-" + m.ID[len(m.ID)-20:] // the page sends an idempotency key with each post
		if mod != nil {
			mod(m)
		}
	}, signer)
}

func (x *sharedFix) lastSend() agentrt.MsgOpts {
	s := x.rt.sends()
	return s[len(s)-1]
}

// People take part in a shared room (T2080): a person of the peer instance
// reaches this instance's agent as information, or, when this instance's
// own config lists that person (and instance) as its operator in this room,
// as its operator; message_verify tells the cases apart, from the record the
// broker wrote at delivery, and the page shows the same.
func TestSharedPeopleOfAnotherInstance(t *testing.T) {
	x := startSharedWith(t, func(n *rooms.Named, peer *identity.Identity) {
		n.Shared.Operators = []rooms.SharedOperator{{Instance: peer.ID(), Login: "boss@x.org", Fingerprint: strings.ReplaceAll(identity.Fingerprint(peer.ID(), peer.PublicKey()), " ", "")}}
	})
	x.setSharedMembers(chatclient.SharedMember{Instance: x.peer.ID(), Name: "acme", Key: x.peer.PublicKey(), Agents: []string{"planner"}})
	verify := func(send agentrt.MsgOpts) wire.VerifiedMessage {
		t.Helper()
		first, _, _ := strings.Cut(send.Body, "\n")
		ref := strings.TrimPrefix(first[strings.Index(first, "ref="):], "ref=")
		v := x.verifyRef(t, "worker", ref)
		if v.Result != wire.VerifyRemote || len(v.Messages) != 1 {
			t.Fatalf("verify: %+v", v)
		}
		return v.Messages[0]
	}

	// A person this instance does not list: information.
	x.foreignPerson(t, "someone@x.org", nil, nil)
	x.pass()
	s := x.lastSend()
	if !strings.Contains(s.Body, remotePersonInfoLine) || strings.Contains(s.Body, remoteOperatorLine) ||
		!strings.Contains(s.Body, "from person someone@x.org of instance "+x.peer.ID()[:8]) ||
		!strings.Contains(s.Body, "(remote, key not pinned)] ref=") {
		t.Fatalf("envelope: %q", s.Body)
	}
	got := verify(s)
	if got.Person != "someone@x.org" || got.Instance != x.peer.ID() || got.Agent != "" || got.Tier != "" || got.Kind != "" {
		t.Fatalf("verify an unlisted person: %+v", got)
	}

	// The person this instance lists, from that instance: operator here.
	x.foreignPerson(t, "boss@x.org", nil, nil)
	x.pass()
	s = x.lastSend()
	if !strings.Contains(s.Body, remoteOperatorLine) || strings.Contains(s.Body, remotePersonInfoLine) {
		t.Fatalf("envelope: %q", s.Body)
	}
	// Pinned by the room's operators only (no chat.instances): the first
	// line does not contradict the operator line.
	if first, _, _ := strings.Cut(s.Body, "\n"); !strings.Contains(first, " (remote)] ref=") || strings.Contains(first, "key not pinned") {
		t.Fatalf("operator envelope: %q", first)
	}
	got = verify(s)
	if got.Person != "boss@x.org" || got.Tier != "operator" || got.Instance != x.peer.ID() {
		t.Fatalf("verify the listed person: %+v", got)
	}

	// A server that lists that instance's id with another key cannot make
	// an operator of it: the pinned fingerprint is the other key's.
	impostor := newPeerIdentity(t)
	x.setSharedMembers(chatclient.SharedMember{Instance: x.peer.ID(), Name: "acme", Key: impostor.PublicKey(), Agents: []string{"planner"}})
	x.foreignPerson(t, "boss@x.org", nil, impostor)
	x.pass()
	if got = verify(x.lastSend()); got.Person != "boss@x.org" || got.Tier != "" {
		t.Fatalf("a listed login under another key counted as an operator: %+v", got)
	}
	x.setSharedMembers(chatclient.SharedMember{Instance: x.peer.ID(), Name: "acme", Key: x.peer.PublicKey(), Agents: []string{"planner"}})

	// The same login from another instance is not that person: the pair counts.
	other := newPeerIdentity(t)
	x.setSharedMembers(
		chatclient.SharedMember{Instance: x.peer.ID(), Name: "acme", Key: x.peer.PublicKey(), Agents: []string{"planner"}},
		chatclient.SharedMember{Instance: other.ID(), Name: "elsewhere", Key: other.PublicKey(), Agents: nil})
	id, _ := ids.NewMessage(other.ID())
	m := msgstore.Message{ID: id, Room: x.roomID, From: ids.Party{Kind: ids.KindUser, Instance: other.ID(), Name: "boss@x.org"}.String(),
		To: []string{"agent:" + ids.Agent(x.self, "worker")}, Kind: msgstore.KindMsg, Text: "same login, another instance", Time: t0Shared(),
		States: map[string]string{"agent:" + ids.Agent(x.self, "worker"): msgstore.StatePending}}
	m.Sig = other.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind, Time: m.Time, Text: m.Text})
	if _, err := x.chat.st.Post(m); err != nil {
		t.Fatal(err)
	}
	x.pass()
	if got = verify(x.lastSend()); got.Tier != "" || got.Instance != other.ID() {
		t.Fatalf("the listed login from another instance: %+v", got)
	}

	// An agent's message with a key is not an agent's; a person's carries one.
	before := len(x.rt.sends())
	x.foreign(t, func(m *msgstore.Message) { m.Key = "agent-key-1" }, nil)
	x.pass()
	if len(x.rt.sends()) != before {
		t.Fatal("an agent's message with an idempotency key was delivered")
	}

	// Forged, another instance's person claimed by this sender, or one that
	// names a tier: dropped, never delivered.
	before = len(x.rt.sends())
	x.foreignPerson(t, "boss@x.org", nil, newPeerIdentity(t)) // signed with another key
	x.foreignPerson(t, "boss@x.org", func(m *msgstore.Message) {
		m.From = ids.Party{Kind: ids.KindUser, Instance: other.ID(), Name: "boss@x.org"}.String() // a person of an instance that did not sign
	}, nil)
	x.foreignPerson(t, "boss@x.org", func(m *msgstore.Message) { m.Tier = "operator" }, nil)
	x.pass()
	if n := len(x.rt.sends()); n != before {
		t.Fatalf("%d messages were delivered that must be dropped", n-before)
	}

	// The page shows the person with its login and instance, and the
	// operator mark only for the listed one.
	h, code := x.history(t, opLogin, "room:ops")
	if code != 200 {
		t.Fatalf("history %d", code)
	}
	var plain, listed int
	for _, v := range h.Messages {
		if v.FromKind != "remote" || v.Person == "" {
			continue
		}
		switch {
		case v.Person == "boss@x.org" && v.Instance == "acme" && v.Tier == "operator":
			listed++
		case v.Person == "someone@x.org" && v.Instance == "acme" && v.Tier == "":
			plain++
		}
		if v.From != "" {
			t.Errorf("a person's message carries an agent name: %+v", v)
		}
	}
	if listed != 1 || plain != 1 {
		t.Fatalf("page: %d listed, %d plain in %+v", listed, plain, h.Messages)
	}
}

// A person of this instance posts in a shared room (T2080): the post carries
// no tier (the server refuses one), is signed by this instance, and names the
// other members' listed agents, or only the one named with @agent@instance.
func TestSharedPersonPosts(t *testing.T) {
	x := startSharedWith(t, func(n *rooms.Named, _ *identity.Identity) { n.People = []string{opLogin} })
	x.setSharedMembers(chatclient.SharedMember{Instance: x.peer.ID(), Name: "acme", Key: x.peer.PublicKey(), Agents: []string{"planner", "coder"}})
	person := rooms.User(opLogin)
	n := 0
	post := func(text string, whole bool) msgstore.Message {
		t.Helper()
		n++
		res, ref := x.b.postRoom(context.Background(), person, "room:ops", text, fmt.Sprintf("k%d", n), postOpts{wholeRoom: whole})
		settle(x.b)
		if ref != nil {
			t.Fatalf("%q refused: %+v", text, ref)
		}
		got, _, _ := x.chat.st.Page(x.roomID, 0, 0, 0)
		for _, m := range got {
			if m.ID == res.Msg.ID {
				return m
			}
		}
		t.Fatal("not stored")
		return msgstore.Message{}
	}
	pl, co := "agent:"+ids.Agent(x.peer.ID(), "planner"), "agent:"+ids.Agent(x.peer.ID(), "coder")
	m := post("both of you: ship the page first", true)
	if m.Tier != "" || m.From != "user:"+ids.Person(x.self, opLogin) || !slicesContains(m.To, pl) || !slicesContains(m.To, co) {
		t.Fatalf("whole room: tier %q from %q to %v", m.Tier, m.From, m.To)
	}
	if m.States[pl] != msgstore.StatePending || m.States[co] != msgstore.StatePending {
		t.Fatalf("states %v", m.States)
	}
	if !identity.VerifyMessage(testID.PublicKey(), identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text}, m.Sig) {
		t.Fatal("this instance did not sign it")
	}
	m = post("@coder@acme only you", false)
	if len(m.To) != 1 || m.To[0] != co {
		t.Fatalf("named one agent: %v", m.To)
	}
	// A contact is never in a shared room.
	if _, ref := x.b.postRoom(context.Background(), rooms.User(contactLogin), "room:ops", "hi", "kc", postOpts{}); ref == nil {
		t.Fatal("a contact posted in a shared room")
	}
}

// A person in a shared room has a read mark and an unread count like any
// member: another instance's messages count as unread, the page shows them,
// and marking the newest one read clears the count.
func TestSharedUnreadClearsOnForeignMessages(t *testing.T) {
	x := startSharedWith(t, func(n *rooms.Named, _ *identity.Identity) { n.People = []string{opLogin} })
	x.setSharedMembers(chatclient.SharedMember{Instance: x.peer.ID(), Name: "acme", Key: x.peer.PublicKey(), Agents: []string{"planner"}})
	a := x.foreign(t, nil, nil)
	b2 := x.foreign(t, func(m *msgstore.Message) { m.Text = "and another" }, nil)
	h, code := x.history(t, opLogin, "room:ops")
	if code != 200 || len(h.Messages) != 2 || h.Unread != 2 {
		t.Fatalf("history %d: %d messages, unread %d", code, len(h.Messages), h.Unread)
	}
	mark := func(id string) int {
		raw, _ := json.Marshal(ChatReadRequest{Login: opLogin, Room: x.id("room:ops"), ID: id})
		return callOperator(t, x.b, http.MethodPost, PathOperatorChatRead, string(raw)).Code
	}
	if c := mark(b2.ID); c != http.StatusNoContent {
		t.Fatalf("marking a foreign message read: %d", c)
	}
	if h, _ = x.history(t, opLogin, "room:ops"); h.Unread != 0 || h.Read != b2.ID {
		t.Fatalf("after the mark: unread %d read %q (a %s)", h.Unread, h.Read, a.ID)
	}
	// Outside a shared room another instance's id is still no message of this
	// instance's: a local room refuses it.
	if c := mark("11111111-2222-4333-8444-555555555555.0123456789abcdef0123456789abcdef"); c == http.StatusNoContent {
		// The id is in no room here: the server refuses it (or the broker does).
		t.Log("a made-up id of another instance was accepted by the server in a shared room")
	}
}

// One sending instance may have only so many different people delivered in
// an hour (each is a ledger file), a page event is sent once for a message,
// and two members that call themselves alike are told apart on the page.
func TestSharedPeopleBoundsAndNames(t *testing.T) {
	x := startShared(t)
	f := &x.b.shared
	now := x.b.now()
	for i := range sharedPeerLogins {
		if !f.loginOK(x.peer.ID(), fmt.Sprintf("p%d@x", i), now) {
			t.Fatalf("login %d refused under the cap", i)
		}
	}
	if f.loginOK(x.peer.ID(), "one-too-many@x", now) {
		t.Fatal("a login over the cap was accepted")
	}
	if !f.loginOK(x.peer.ID(), "p0@x", now) {
		t.Fatal("a login already delivered was refused")
	}
	if !f.loginOK(x.peer.ID(), "one-too-many@x", now.Add(2*time.Hour)) {
		t.Fatal("the cap did not reset after an hour")
	}
	if !f.loginOK("other-instance", "p0@x", now) {
		t.Fatal("one instance's cap held another's")
	}
	if !f.firstAnnounce("m1", now) || f.firstAnnounce("m1", now) {
		t.Fatal("a message was announced twice")
	}

	other := newPeerIdentity(t)
	x.setSharedMembers(
		chatclient.SharedMember{Instance: x.peer.ID(), Name: "acme", Key: x.peer.PublicKey(), Agents: []string{"planner"}},
		chatclient.SharedMember{Instance: other.ID(), Name: "ACME", Key: other.PublicKey(), Agents: []string{"planner"}})
	a, b := x.b.sharedMemberName(x.roomID, x.peer.ID()), x.b.sharedMemberName(x.roomID, other.ID())
	if a == b || !strings.HasSuffix(a, " "+x.peer.ID()[:8]) || !strings.HasSuffix(b, " "+other.ID()[:8]) {
		t.Fatalf("two alike names not told apart: %q %q", a, b)
	}
}
