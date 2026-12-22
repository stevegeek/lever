package host

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/state"
)

// newTestIdentity is an identity in a fresh state directory.
func newTestIdentity(t *testing.T) *identity.Identity {
	t.Helper()
	return newTestIdentityIn(t, t.TempDir())
}

// newTestIdentityIn makes the identity of the state directory dir.
func newTestIdentityIn(t *testing.T, dir string) *identity.Identity {
	t.Helper()
	iid, err := state.State{Dir: dir}.EnsureInstanceID()
	if err != nil {
		t.Fatal(err)
	}
	held, err := identity.Lock(identity.Dir(dir))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Unlock()
	id, err := identity.Create(held, iid)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// hubApp is an instance with a central chat server whose card is server's,
// with chat.server.admin_socket sock ("" for none) and the rest of extra.
// The key is refused in a file, so sock is set on the loaded App.
func hubApp(t *testing.T, server *identity.Identity, sock, extra string) *config.App {
	t.Helper()
	card := server.Card(identity.KindServer, "relay", "")
	chat := "chat:\n  server:\n    url: https://relay.example.com:7443\n    card: relay.card.json\n    fingerprint: \"" + card.Fingerprint() + "\"\n"
	dir := writeInstance(t, chat+extra)
	if err := os.WriteFile(filepath.Join(dir, "relay.card.json"), card.Marshal(), 0o644); err != nil {
		t.Fatal(err)
	}
	app, err := config.LoadNoHostChecks(filepath.Join(dir, config.CanonicalName))
	if err != nil {
		t.Fatal(err)
	}
	app.Chat.Server.AdminSocket = sock
	return app
}

// The chat row's words on chat.hub, and a failure when the hub's key does
// not match its pin.
func TestDoctorHubRows(t *testing.T) {
	if got := hubDetail(nil); got != "" {
		t.Fatalf("no chat.hub: %q", got)
	}
	got := hubDetail(&broker.ChatHubStatus{Joined: 2, Ignored: map[string]int{"third-member": 1, "cap": 3}, HubKey: broker.HubKeyMatch})
	if got != "; hub rooms: 2 joined, not joined: cap 3, third-member 1; the hub's key matches its pin" {
		t.Fatalf("detail %q", got)
	}
	if got := hubDetail(&broker.ChatHubStatus{HubKey: broker.HubKeyAbsent}); !strings.Contains(got, "0 joined; the hub is in no room") {
		t.Fatalf("absent %q", got)
	}
	live := func(resp broker.ChatDroppedResponse) checkResult {
		return checkChatLive(func(out *broker.ChatDroppedResponse) error { *out = resp; return nil })
	}
	r := live(broker.ChatDroppedResponse{On: true, HubRooms: &broker.ChatHubStatus{HubKey: broker.HubKeyMismatch, Ignored: map[string]int{"hub-key": 1}}})
	if r.ok || !strings.Contains(r.detail, "not the one chat.instances pins") || r.fix == "" {
		t.Fatalf("mismatch: %+v", r)
	}
	r = live(broker.ChatDroppedResponse{On: true, HubRooms: &broker.ChatHubStatus{Joined: 1, HubKey: broker.HubKeyMatch},
		Shared: []broker.ChatSharedStatus{{Room: "hub-0123456789abcdef0123456789abcdef", Source: "hub", Member: true, Delivered: 4}}})
	if !r.ok || !strings.Contains(r.detail, "hub room hub-0123456789abcdef0123456789abcdef: 4 delivered") || !strings.Contains(r.detail, "1 joined") {
		t.Fatalf("joined: %+v", r)
	}
}

// On a hub, a listener that is not loopback fails (the stakes are every
// operator's); elsewhere it stays a warning.
func TestDoctorRoomAdminFailsOnNonLoopbackBind(t *testing.T) {
	remote := "remote:\n  enabled: true\n  base_url: \"https://demo.tailnet.ts.net\"\n  allowed_users: [op@example.com]\n  bind: 10.0.0.5\n"
	srv := newTestIdentity(t)
	sock := filepath.Join(t.TempDir(), "admin", "admin.sock")
	if r := checkRemoteExposure(hubApp(t, srv, sock, remote)); r.ok || r.fix == "" || !strings.Contains(r.detail, "chat.server.admin_socket") {
		t.Fatalf("hub with a non-loopback bind: %+v", r)
	}
	if r := checkRemoteExposure(hubApp(t, srv, "", remote)); !r.ok || r.fix == "" {
		t.Fatalf("no hub: want a warning, got %+v", r)
	}
	loop := "remote:\n  enabled: true\n  base_url: \"https://demo.tailnet.ts.net\"\n  allowed_users: [op@example.com]\n"
	if r := checkRemoteExposure(hubApp(t, srv, sock, loop)); !r.ok || r.fix != "" {
		t.Fatalf("hub on loopback: %+v", r)
	}
}

// writeBook writes a room book in st holding one shared page room id.
func writeBook(t *testing.T, st state.State, sharedID string) {
	t.Helper()
	if err := os.MkdirAll(st.RoomBook(), 0o700); err != nil {
		t.Fatal(err)
	}
	line := `{"room":{"key":"page:0123456789abcdef0123456789abcdef","name":"joint","made_by":"op@x","made_at":"2026-12-01T00:00:00Z","members":[],"shared_id":"` + sharedID + `"}}` + "\n"
	if err := os.WriteFile(filepath.Join(st.RoomBook(), "book.json"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The room admin row: not a hub; a socket directory others may reach; a
// socket that does not answer or is another server's; a server room this
// instance made that its book does not hold; and all well.
func TestDoctorRoomsAdmin(t *testing.T) {
	srv := newTestIdentity(t)
	st := state.State{Dir: t.TempDir()}
	// A room's hub on the server is the identity's id, not the state
	// directory's instance id.
	self := newTestIdentityIn(t, st.Dir).ID()
	called := false
	stateOf := func(as chatserver.AdminState, err error) adminStater {
		return func(context.Context) (chatserver.AdminState, error) { called = true; return as, err }
	}
	if r := checkRoomsAdmin(hubApp(t, srv, "", ""), st, stateOf(chatserver.AdminState{}, nil)); !r.ok || called {
		t.Fatalf("not a hub: %+v (called %v)", r, called)
	}
	dir := filepath.Join(t.TempDir(), "admin")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	app := hubApp(t, srv, filepath.Join(dir, "admin.sock"), "")
	if r := checkRoomsAdmin(app, st, stateOf(chatserver.AdminState{}, nil)); r.ok || !strings.Contains(r.fix, "chmod 700") || called {
		t.Fatalf("a directory others reach: %+v", r)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if r := checkRoomsAdmin(app, st, stateOf(chatserver.AdminState{}, errors.New("connection refused"))); r.ok || !strings.Contains(r.detail, "does not answer") {
		t.Fatalf("no answer: %+v", r)
	}
	if r := checkRoomsAdmin(app, st, stateOf(chatserver.AdminState{Server: newTestIdentity(t).ID()}, nil)); r.ok || !strings.Contains(r.detail, "another chat server") {
		t.Fatalf("another server: %+v", r)
	}
	kept := srv.ID() + ".r" + strings.Repeat("a", 32)
	leaked := srv.ID() + ".r" + strings.Repeat("b", 32)
	others := srv.ID() + ".r" + strings.Repeat("c", 32)
	writeBook(t, st, kept)
	as := chatserver.AdminState{Server: srv.ID(), Rooms: []chatserver.SharedRoom{{ID: kept, Hub: self}, {ID: leaked, Hub: self}, {ID: others}}}
	r := checkRoomsAdmin(app, st, stateOf(as, nil))
	if !r.ok || r.fix == "" || !strings.Contains(r.detail, leaked) || strings.Contains(r.detail, others) || strings.Contains(r.detail, kept) ||
		!strings.Contains(r.fix, "lever chat admin room delete") {
		t.Fatalf("a leaked room: %+v", r)
	}
	as.Rooms = as.Rooms[:1]
	if r := checkRoomsAdmin(app, st, stateOf(as, nil)); !r.ok || r.fix != "" || !strings.Contains(r.detail, "1 room made by this instance, all in its room book") {
		t.Fatalf("all well: %+v", r)
	}
}

// The operator record: none yet, private, or one another user may change.
func TestDoctorOperatorSeen(t *testing.T) {
	srv := newTestIdentity(t)
	app := hubApp(t, srv, "", "")
	st := state.State{Dir: t.TempDir()}
	if r := checkOperatorSeen(app, st); !r.ok {
		t.Fatalf("none yet: %+v", r)
	}
	p := filepath.Join(st.Dir, "chat-operator-seen.json")
	if err := os.WriteFile(p, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := checkOperatorSeen(app, st); r.ok || !strings.Contains(r.fix, "chmod 600") {
		t.Fatalf("readable by others: %+v", r)
	}
	if err := os.Chmod(p, 0o600); err != nil {
		t.Fatal(err)
	}
	if r := checkOperatorSeen(app, st); !r.ok {
		t.Fatalf("private: %+v", r)
	}
	if r := checkOperatorSeen(&config.App{}, st); !r.ok || !strings.Contains(r.detail, "not on a central server") {
		t.Fatalf("local chat: %+v", r)
	}
}

// The chat row names each pinned owner's rooms and the feed's rows of
// other instances not delivered (W9).
func TestDoctorChatJoinedDetail(t *testing.T) {
	d := joinedDetail(broker.ChatDroppedResponse{On: true,
		Joined: []broker.JoinedOwner{{Instance: "x", Listed: 3, Joined: 1, Shown: 2, Refused: map[string]int{"unpinned member": 1}},
			{Instance: "y", Unresolved: true}},
		Feed: map[string]map[string]uint64{"r": {"unverified": 2}}})
	for _, w := range []string{"3 rooms listed, 1 joined, 2 shown", "unpinned member 1", "unverified 2",
		"instance y: 0 rooms listed", "give its pin a card:, or have that instance make a room with this one"} {
		if !strings.Contains(d, w) {
			t.Fatalf("detail %q lacks %q", d, w)
		}
	}
	if joinedDetail(broker.ChatDroppedResponse{On: true}) != "" {
		t.Fatal("a detail with nothing joined")
	}
}
