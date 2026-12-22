package brokerctl

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/chatserver"
	"github.com/stevegeek/lever/internal/identity"
)

// fakeRoomsClient records the calls past State.
type fakeRoomsClient struct {
	server string
	err    error // answered by every call but State
	calls  []string
	hub    string
	open   []chatserver.SharedMember
	rooms  []chatserver.SharedRoom
}

func (f *fakeRoomsClient) State(context.Context) (chatserver.AdminState, error) {
	return chatserver.AdminState{Server: f.server, Members: []chatserver.AdminMember{{ID: "i1", Name: "one", Fingerprint: "fp"}},
		Rooms: f.rooms}, nil
}

func (f *fakeRoomsClient) Open(_ context.Context, name, hub string, ms []chatserver.SharedMember) (chatserver.SharedRoom, error) {
	f.calls, f.hub, f.open = append(f.calls, "open "+name), hub, ms
	return chatserver.SharedRoom{ID: "room-id"}, f.err
}

func (f *fakeRoomsClient) Member(_ context.Context, room, inst string, _ []string) error {
	f.calls = append(f.calls, "member "+room+" "+inst)
	return f.err
}

func (f *fakeRoomsClient) Leave(_ context.Context, room, inst string) error {
	f.calls = append(f.calls, "leave "+room+" "+inst)
	return f.err
}

func (f *fakeRoomsClient) Delete(_ context.Context, room string) error {
	f.calls = append(f.calls, "delete "+room)
	return f.err
}

// every call of the adapter, once.
func allRoomsAdminCalls(a *roomsAdmin) []error {
	ctx := context.Background()
	_, e1 := a.Open(ctx, "n", []broker.RoomsAdminMember{{Instance: "hub"}, {Instance: "i1", Agents: []string{"w"}}})
	e2 := a.Member(ctx, "r", broker.RoomsAdminMember{Instance: "i1", Agents: []string{"w"}})
	e3 := a.Leave(ctx, "r", "i1")
	e4 := a.Delete(ctx, "r")
	_, e5 := a.Instances(ctx)
	return []error{e1, e2, e3, e4, e5}
}

// The adapter refuses every call, before any reaches the socket, when the
// socket's server is not the pinned one (or no server is pinned).
func TestRoomsAdminRefusesOtherServer(t *testing.T) {
	for _, pinned := range []string{"pinned", ""} {
		f := &fakeRoomsClient{server: "another"}
		a := &roomsAdmin{c: f, server: pinned, self: "hub"}
		for i, err := range allRoomsAdminCalls(a) {
			if !errors.Is(err, errOtherServer) {
				t.Fatalf("pin %q, call %d: %v", pinned, i, err)
			}
		}
		if len(f.calls) != 0 {
			t.Fatalf("calls reached the socket: %v", f.calls)
		}
	}
}

// With the pinned server, the calls pass through: Open names this instance
// as the hub, a 404 is the broker's not-found, and Instances is the state's
// members.
func TestRoomsAdminCallsPinnedServer(t *testing.T) {
	f := &fakeRoomsClient{server: "pinned", rooms: []chatserver.SharedRoom{{ID: "r", Hub: "hub"}}}
	a := &roomsAdmin{c: f, server: "pinned", self: "hub"}
	for i, err := range allRoomsAdminCalls(a) {
		if err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	want := []string{"open n", "member r i1", "leave r i1", "delete r"}
	if !slices.Equal(f.calls, want) || f.hub != "hub" || len(f.open) != 2 || f.open[1].Agents[0] != "w" {
		t.Fatalf("calls %v hub %q open %+v", f.calls, f.hub, f.open)
	}
	if got, _ := a.Instances(context.Background()); len(got) != 1 || got[0] != (broker.RoomsAdminInstance{ID: "i1", Name: "one", Fingerprint: "fp"}) {
		t.Fatalf("instances %+v", got)
	}
	f.err = chatserver.ErrAdminNotFound
	if err := a.Delete(context.Background(), "r"); !errors.Is(err, broker.ErrRoomsAdminNotFound) {
		t.Fatalf("delete of a missing room: %v", err)
	}
	f.err = errors.New("boom")
	if err := a.Leave(context.Background(), "r", "i1"); err == nil || errors.Is(err, broker.ErrRoomsAdminNotFound) {
		t.Fatalf("other error: %v", err)
	}
}

// Member, Leave and Delete act only on a room the server lists as this
// hub's: one of another hub, one made with lever chat admin, and one the
// server does not list are not found, and no call reaches the socket.
func TestRoomsAdminActsOnlyOnItsOwnRooms(t *testing.T) {
	f := &fakeRoomsClient{server: "pinned", rooms: []chatserver.SharedRoom{{ID: "other", Hub: "another-hub"}, {ID: "admin"}}}
	a := &roomsAdmin{c: f, server: "pinned", self: "hub"}
	ctx := context.Background()
	for _, room := range []string{"other", "admin", "unlisted"} {
		for i, err := range []error{
			a.Member(ctx, room, broker.RoomsAdminMember{Instance: "i1"}), a.Leave(ctx, room, "i1"), a.Delete(ctx, room),
		} {
			if !errors.Is(err, broker.ErrRoomsAdminNotFound) {
				t.Errorf("room %s, call %d: %v", room, i, err)
			}
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("calls reached the socket: %v", f.calls)
	}
}

// On a hub (pins set), Open and Member put in a room only this instance and
// the pinned ones.
func TestRoomsAdminOnlyPinnedMembers(t *testing.T) {
	f := &fakeRoomsClient{server: "pinned", rooms: []chatserver.SharedRoom{{ID: "r", Hub: "hub"}}}
	a := &roomsAdmin{c: f, server: "pinned", self: "hub", pins: map[string]bool{"i1": true}}
	ctx := context.Background()
	if _, err := a.Open(ctx, "n", []broker.RoomsAdminMember{{Instance: "hub"}, {Instance: "i2"}}); !errors.Is(err, errNotPinned) {
		t.Fatalf("open with i2: %v", err)
	}
	if err := a.Member(ctx, "r", broker.RoomsAdminMember{Instance: "i2"}); !errors.Is(err, errNotPinned) {
		t.Fatalf("member i2: %v", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("calls reached the socket: %v", f.calls)
	}
	if _, err := a.Open(ctx, "n", []broker.RoomsAdminMember{{Instance: "hub"}, {Instance: "i1"}}); err != nil {
		t.Fatal(err)
	}
	if err := a.Member(ctx, "r", broker.RoomsAdminMember{Instance: "i1"}); err != nil {
		t.Fatal(err)
	}
}

// startChat in central mode marks chat central, puts the operator record in
// the state directory, keeps the instance's rooms on records on the
// central server, and never holds a rooms admin (W9: the admin socket is
// removed, and refused by config).
func TestChatConfigCentralOnRecords(t *testing.T) {
	srvID := newID(t)
	for _, sock := range []string{"", "/run/chat-server/admin/admin.sock"} {
		app, st, _ := centralState(t, "https://127.0.0.1:1", func(*identity.Identity) identity.Card {
			return srvID.Card(identity.KindServer, "relay", "")
		})
		app.Chat.Server.AdminSocket = sock
		s := startChat(context.Background(), app, st, ServeEnv{})
		cfg := s.cfg
		s.stop()
		if !cfg.Central || cfg.OperatorSeenPath != filepath.Join(st.Dir, "chat-operator-seen.json") {
			t.Fatalf("central %v seen %q", cfg.Central, cfg.OperatorSeenPath)
		}
		if cfg.RoomsAdmin != nil {
			t.Fatal("a rooms admin")
		}
		if cfg.Records == nil || cfg.Records.Dir != st.ChatRecords() || cfg.Records.Server == nil || cfg.Records.SavePins == nil {
			t.Fatalf("records %+v", cfg.Records)
		}
	}
}
