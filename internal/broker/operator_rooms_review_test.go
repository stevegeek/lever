package broker

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/rooms"
)

// The confirm is bound to the change it showed: a first request with any
// token but the right one is asked; a token confirms only its own change;
// once the room moves on, the old token is asked again with a fresh one.
func TestRoomConfirmTokenBound(t *testing.T) {
	f, _ := bookBroker(t)
	cr := f.create(t, opLogin, "plans", []string{"scratch"}, nil, false)
	add := func(person, agent, token string) *httptest.ResponseRecorder {
		return roomsPost(t, f.b, PathOperatorRoomsAdd, RoomMemberRequest{Login: opLogin, Room: cr.ID, Person: person, Agent: agent, Token: token})
	}
	// A made-up token is a first request: asked, with a token.
	rec := add(contactLogin, "", "made-up")
	wantRefusal(t, "a made-up token", rec, http.StatusConflict, ReasonRoomConfirm)
	tok := confirmToken(rec)
	if at, mac, ok := strings.Cut(tok, "."); !ok || at == "" || len(mac) != 64 {
		t.Fatalf("token %q", tok)
	}
	// Another login cannot use it.
	wantRefusal(t, "another operator's resend", roomsPost(t, f.b, PathOperatorRoomsAdd, RoomMemberRequest{Login: op2Login, Room: cr.ID, Person: contactLogin, Token: tok}),
		http.StatusConflict, ReasonRoomConfirm)
	// The room moves on (worker joins): the old token no longer fits.
	if rec := add("", "worker", ""); rec.Code != http.StatusOK {
		t.Fatalf("add worker: %d %s", rec.Code, rec.Body)
	}
	rec = add(contactLogin, "", tok)
	wantRefusal(t, "a token for the room as it was", rec, http.StatusConflict, ReasonRoomConfirm)
	fresh := confirmToken(rec)
	if fresh == tok || fresh == "" {
		t.Fatalf("fresh token %q", fresh)
	}
	if rec := add(contactLogin, "", fresh); rec.Code != http.StatusOK {
		t.Fatalf("confirmed add: %d %s", rec.Code, rec.Body)
	}
	// A create's token names its room: another name is asked again.
	req := RoomCreateRequest{Login: opLogin, Name: "deals", Agents: []string{"scratch"}, People: []string{contactLogin}}
	rec = roomsPost(t, f.b, PathOperatorRoomsCreate, req)
	tok = confirmToken(rec)
	other := req
	other.Name, other.Token = "other", tok
	wantRefusal(t, "a token for another name", roomsPost(t, f.b, PathOperatorRoomsCreate, other), http.StatusConflict, ReasonRoomConfirm)
	req.Token = tok
	if rec := roomsPost(t, f.b, PathOperatorRoomsCreate, req); rec.Code != http.StatusCreated {
		t.Fatalf("confirmed create: %d %s", rec.Code, rec.Body)
	}
	// A token has a bounded life: past confirmLife the same change is asked
	// again with a fresh token, inside it the token confirms.
	req = RoomCreateRequest{Login: opLogin, Name: "later", Agents: []string{"scratch"}, People: []string{contactLogin}}
	t0 := time.Now()
	f.b.clock = func() time.Time { return t0 }
	req.Token = confirmToken(roomsPost(t, f.b, PathOperatorRoomsCreate, req))
	f.b.clock = func() time.Time { return t0.Add(confirmLife + time.Minute) }
	rec = roomsPost(t, f.b, PathOperatorRoomsCreate, req)
	wantRefusal(t, "an expired token", rec, http.StatusConflict, ReasonRoomConfirm)
	if again := confirmToken(rec); again == req.Token || again == "" {
		t.Fatalf("no fresh token after expiry: %q", again)
	}
	f.b.clock = func() time.Time { return t0.Add(confirmLife - time.Minute) }
	if rec := roomsPost(t, f.b, PathOperatorRoomsCreate, req); rec.Code != http.StatusCreated {
		t.Fatalf("a token inside its life: %d %s", rec.Code, rec.Body)
	}
	// A token with its time changed does not verify.
	req2 := RoomCreateRequest{Login: opLogin, Name: "forged", Agents: []string{"scratch"}, People: []string{contactLogin}}
	f.b.clock = func() time.Time { return t0 }
	tok = confirmToken(roomsPost(t, f.b, PathOperatorRoomsCreate, req2))
	_, mac, _ := strings.Cut(tok, ".")
	req2.Token = strconv.FormatInt(t0.Add(time.Minute).Unix(), 10) + "." + mac
	wantRefusal(t, "a token with a changed time", roomsPost(t, f.b, PathOperatorRoomsCreate, req2), http.StatusConflict, ReasonRoomConfirm)
	// A remove takes no token.
	wantRefusal(t, "a token on a remove", roomsPost(t, f.b, PathOperatorRoomsRemove, RoomMemberRequest{Login: opLogin, Room: cr.ID, Agent: "worker", Token: "x"}),
		http.StatusBadRequest, ReasonBadRequest)
}

// The rate holds under parallel changes: checked and counted under the
// book's lock, so 70 creates at once make exactly 60 rooms.
func TestRoomRateParallel(t *testing.T) {
	f, _ := bookBroker(t)
	var wg sync.WaitGroup
	var made, limited atomic.Int32
	for i := range 70 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := roomsPost(t, f.b, PathOperatorRoomsCreate, RoomCreateRequest{Login: opLogin, Name: "p" + string(rune('a'+i/26)) + string(rune('a'+i%26))})
			switch {
			case rec.Code == http.StatusCreated:
				made.Add(1)
			case reasonOf(rec) == ReasonRoomRate:
				limited.Add(1)
			}
		}()
	}
	wg.Wait()
	// 64 page rooms is a cap too: the rate is reached first only if no
	// more than 60 were made.
	if made.Load() != roomChangesPerHour || limited.Load() != 70-roomChangesPerHour {
		t.Fatalf("made %d, rate-limited %d", made.Load(), limited.Load())
	}
}

// A contact's unread count starts at its join: messages from before it, in
// a configured room or a page room, are not counted, whatever the server
// counts from its mark.
func TestUnreadStartsAtJoin(t *testing.T) {
	club := rooms.Named{Name: "club", Members: []string{"scratch"}, People: []string{opLogin, contactLogin}}
	f, _ := bookBroker(t, func(c *Config) { c.Dispatch.Rooms.Named = append(c.Dispatch.Rooms.Named, club) })
	start := f.b.book.since
	for range 3 {
		f.seed(t, "room:club", rooms.User(opLogin), start.Add(-time.Hour), nil)
	}
	f.seed(t, "room:club", rooms.User(opLogin), start.Add(time.Hour), nil)
	cr := f.create(t, opLogin, "plans", []string{"scratch"}, []string{contactLogin}, true)
	key := f.keyOf(t, cr.ID)
	// Seeded after the add with times before it: the server counts them.
	for range 2 {
		f.seed(t, key, rooms.User(opLogin), start.Add(-time.Hour), nil)
	}
	f.seed(t, key, rooms.User(opLogin), time.Now().Add(time.Hour), nil)
	out, code := f.roomsOf(t, contactLogin)
	if code != http.StatusOK {
		t.Fatalf("rooms: %d", code)
	}
	got := map[string]int{}
	for _, r := range out.Rooms {
		got[r.Name] = r.Unread
		if (r.Name == "club" || r.Name == "plans") && r.Shape != ShapeGroup {
			t.Fatalf("room %s with a contact: shape %q", r.Name, r.Shape)
		}
	}
	// plans: the "made this room" line and the newest post; the server
	// counts four.
	if got["club"] != 1 || got["plans"] != 2 {
		t.Fatalf("unread %v", got)
	}
	// An operator, unbounded, counts what the server counts.
	out, _ = f.roomsOf(t, opLogin)
	for _, r := range out.Rooms {
		if r.Name == "club" && r.Unread != 0 {
			t.Fatalf("the operator's own posts counted: %d", r.Unread)
		}
	}
}

// An operator made a contact joins its page rooms again at the next start:
// it does not read what was said while it was an operator.
func TestDemotedOperatorRejoins(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "rooms")
	f := chatBroker(t, bookOpts(dir)...)
	cr := f.create(t, opLogin, "plans", []string{"scratch"}, []string{op2Login}, false)
	key := f.keyOf(t, cr.ID)
	if m := f.b.book.rooms[0].Members; m[len(m)-1].Tier != rooms.TierOperator {
		t.Fatalf("tier not stored: %+v", m)
	}
	before := time.Now()
	g := chatBroker(t, append(bookOpts(dir), func(c *Config) {
		c.Dispatch.Rooms.Operators = []string{opLogin}
		c.Dispatch.Rooms.Contacts[op2Login] = []string{"scratch"}
		c.Dispatch.Rooms.RoomContacts = append(c.Dispatch.Rooms.RoomContacts, op2Login)
	})...)
	at, ok := g.b.joins.joined(key, rooms.User(op2Login))
	if !ok || at.Before(before) {
		t.Fatalf("the demoted operator keeps its old join: %v %v", at, ok)
	}
	k, err := openBook(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range k.rooms[0].Members {
		if m.Party == rooms.User(op2Login) && (m.Tier != rooms.TierContact || m.AddedAt.Before(before)) {
			t.Fatalf("not written: %+v", m)
		}
	}
}

// A start whose book did not open leaves its stamp: the next start raises
// every kept join to now, since a party may have left and come back
// unseen. A clean restart keeps them.
func TestStaleJoinsAfterAFailedStart(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "rooms")
	club := rooms.Named{Name: "club", Members: []string{"scratch"}, People: []string{opLogin, contactLogin}}
	withClub := func(c *Config) { c.Dispatch.Rooms.Named = append(c.Dispatch.Rooms.Named, club) }
	f := chatBroker(t, append(bookOpts(dir), withClub)...)
	first, _ := f.b.joins.joined("room:club", rooms.User(contactLogin))
	g := chatBroker(t, append(bookOpts(dir), withClub)...)
	if at, _ := g.b.joins.joined("room:club", rooms.User(contactLogin)); !at.Equal(first) {
		t.Fatalf("a clean restart moved the join: %v from %v", at, first)
	}
	book := filepath.Join(dir, bookFileName)
	if err := os.Chmod(book, 0o644); err != nil {
		t.Fatal(err)
	}
	if h := chatBroker(t, append(bookOpts(dir), withClub)...); h.b.book != nil {
		t.Fatal("an unsafe book was opened")
	}
	if err := os.Chmod(book, 0o600); err != nil {
		t.Fatal(err)
	}
	i := chatBroker(t, append(bookOpts(dir), withClub)...)
	if at, _ := i.b.joins.joined("room:club", rooms.User(contactLogin)); !at.After(first) {
		t.Fatalf("a join kept across a start with no book: %v", at)
	}
}

// A failed write still changes the memory copy: syncJoins forgets, and
// configuredJoin keeps its time without writing again at each look.
func TestJoinsInMemoryWhenTheWriteFails(t *testing.T) {
	k, err := openBook(filepath.Join(t.TempDir(), "rooms"))
	if err != nil {
		t.Fatal(err)
	}
	k.member = func(rooms.Party) (time.Time, string) { return time.Time{}, "" }
	if err := k.syncJoins(map[string][]rooms.Party{"room:club": {rooms.Agent("scratch")}}); err != nil {
		t.Fatal(err)
	}
	var writes atomic.Int32
	k.writeFile = func(string, string, []byte) error { writes.Add(1); return errors.New("disk full") }
	if err := k.syncJoins(map[string][]rooms.Party{}); err == nil || len(k.joins) != 0 {
		t.Fatalf("forget: %v %+v", err, k.joins)
	}
	writes.Store(0)
	at := k.configuredJoin("room:club", rooms.Agent("worker"))
	if again := k.configuredJoin("room:club", rooms.Agent("worker")); !again.Equal(at) || writes.Load() != 1 {
		t.Fatalf("join moved %v -> %v, %d writes", at, again, writes.Load())
	}
}

// One rule for a spawned agent's first join of a configured room, at the
// start and at a later look: its record's creation, or the book's opening
// if that is later.
func TestSpawnedAgentConfiguredJoin(t *testing.T) {
	k, err := openBook(filepath.Join(t.TempDir(), "rooms"))
	if err != nil {
		t.Fatal(err)
	}
	created := map[string]time.Time{"s-old": k.since.Add(-time.Hour), "s-new": k.since.Add(time.Minute)}
	k.member = func(p rooms.Party) (time.Time, string) { return created[p.Name], "" }
	if err := k.syncJoins(map[string][]rooms.Party{"room:club": {rooms.Agent("s-old")}}); err != nil {
		t.Fatal(err)
	}
	if k.joins[0].At != k.since {
		t.Fatalf("at the start: %v, want %v", k.joins[0].At, k.since)
	}
	// First seen after the start.
	if at := k.configuredJoin("room:club", rooms.Agent("s-new")); !at.Equal(created["s-new"]) {
		t.Fatalf("after the start: %v, want %v", at, created["s-new"])
	}
	if at := k.configuredJoin("room:club", rooms.Agent("s-old")); !at.Equal(k.since) {
		t.Fatalf("again: %v", at)
	}
}

// readBook refuses a book this broker did not write: a bad key or name,
// a room, member, join or stamp twice, and a line too long to read.
func TestReadBookValidates(t *testing.T) {
	room := func(key, name, members string) string {
		return `{"room":{"key":"` + key + `","name":"` + name + `","made_by":"op@x","made_at":"2026-12-01T00:00:00Z","members":[` + members + `]}}`
	}
	k1, k2 := "page:0123456789abcdef0123456789abcdef", "page:fedcba9876543210fedcba9876543210"
	m := `{"party":{"kind":"agent","name":"scratch"},"added_by":"op@x","added_at":"2026-12-01T00:00:00Z"}`
	join := `{"join":{"room":"room:club","party":{"kind":"agent","name":"scratch"},"at":"2026-12-01T00:00:00Z"}}`
	stamp := `{"synced":"2026-12-01T00:00:00Z"}`
	good := room(k1, "plans", m) + "\n" + join + "\n" + stamp + "\n"
	cases := map[string]string{
		"a bad key":         room("page:xyz", "plans", ""),
		"a bad name":        room(k1, "Plans", ""),
		"the reserved name": room(k1, "candidates", ""),
		"a key twice":       room(k1, "plans", "") + "\n" + room(k1, "deals", ""),
		"a name twice":      room(k1, "plans", "") + "\n" + room(k2, "plans", ""),
		"a member twice":    room(k1, "plans", m+","+m),
		"a join twice":      join + "\n" + join,
		"a page join":       strings.Replace(join, "room:club", k1, 1),
		"two stamps":        stamp + "\n" + stamp,
		"two things":        `{"synced":"2026-12-01T00:00:00Z","join":{"room":"room:club","party":{"kind":"agent","name":"x"},"at":"2026-12-01T00:00:00Z"}}`,
		"a long line":       room(k1, "plans", "") + "\n" + `{"room":{"name":"` + strings.Repeat("a", 1<<20) + `"}}`,
	}
	for what, body := range cases {
		p := filepath.Join(t.TempDir(), bookFileName)
		if err := os.WriteFile(p, []byte(body+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := readBook(p); err == nil {
			t.Errorf("%s: read", what)
		}
	}
	p := filepath.Join(t.TempDir(), bookFileName)
	_ = os.WriteFile(p, []byte(good), 0o600)
	if rs, js, synced, err := readBook(p); err != nil || len(rs) != 1 || len(js) != 1 || synced.IsZero() {
		t.Fatalf("a good book: %v %v %v %v", rs, js, synced, err)
	}
}

// One look at the book checks each party once, however many rooms hold
// it.
func TestPageRoomsChecksEachPartyOnce(t *testing.T) {
	k, err := openBook(filepath.Join(t.TempDir(), "rooms"))
	if err != nil {
		t.Fatal(err)
	}
	k.member = func(rooms.Party) (time.Time, string) { return time.Time{}, "" }
	for _, name := range []string{"a", "b", "c"} {
		if _, rf := k.create(opLogin, name, []rooms.Party{rooms.Agent("scratch")}, bookChange{}); rf != nil {
			t.Fatal(rf)
		}
	}
	var calls atomic.Int32
	k.member = func(rooms.Party) (time.Time, string) { calls.Add(1); return time.Time{}, "" }
	if prs := k.PageRooms(); len(prs) != 3 || calls.Load() != 2 {
		t.Fatalf("%d rooms, %d checks for 2 parties", len(prs), calls.Load())
	}
}
