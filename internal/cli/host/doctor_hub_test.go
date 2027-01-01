package host

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/state"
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
// other instances not delivered.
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
	r := checkChatLive(func(out *broker.ChatDroppedResponse) error {
		*out = broker.ChatDroppedResponse{On: true, Joined: []broker.JoinedOwner{{Instance: "x", Patterns: []broker.JoinPatternMatch{
			{Entry: "template:review"}, {Entry: "*", Count: 9, Agents: []string{"demo", "review-aaaaaa"}, NoRoom: 2}}}}}
		return nil
	})
	if !r.ok || r.fix != "" || !strings.Contains(r.detail, "join.agents template:review matches 0 agents now") ||
		!strings.Contains(r.detail, "join.agents * matches 9 agents now (demo, review-aaaaaa, and 7 more), 2 with no room") {
		t.Fatalf("patterns: %+v", r)
	}
	if d := patternDetail(broker.JoinPatternMatch{Entry: "*", Count: 3, NoRoom: 3, Bounds: map[string]int{"b": 1, "a": 2}, NextFree: "2027-01-02T03:04:05Z"}); !strings.HasSuffix(d,
		"3 with no room with that instance yet; 2 at the bound of a; 1 at the bound of b; the next deleted room is freed after 2027-01-02T03:04:05Z") {
		t.Fatalf("bounds: %q", d)
	}
	if joinedDetail(broker.ChatDroppedResponse{On: true}) != "" {
		t.Fatal("a detail with nothing joined")
	}
}
