package host

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/broker"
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
// and the rest of extra.
func hubApp(t *testing.T, server *identity.Identity, extra string) *config.App {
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

// The operator record: none yet, private, or one another user may change.
func TestDoctorOperatorSeen(t *testing.T) {
	srv := newTestIdentity(t)
	app := hubApp(t, srv, "")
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
