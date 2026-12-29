package chatserver

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
)

// shared is a record of f.room with o and m open from rt0, at rev and the
// clock.
func (f *rfix) shared(rev uint64, cut time.Time) []byte {
	return sign(f.t, f.o, f.room, rev, f.clock, cut, ent(f.o, rt0, time.Time{}, "alpha", "op@example.com"), ent(f.m, rt0, time.Time{}, "beta"))
}

// TestPutChecks: the PUT checks of 3.1, each refused with its status, and
// nothing stored by a refused write.
func TestPutChecks(t *testing.T) {
	f := newRFix(t, nil)
	rev1 := f.shared(1, rt0)
	f.mustPut(f.o, rev1)
	f.clock = rt0.Add(time.Minute)
	rev2 := f.shared(2, rt0)

	unserved := newIdentity(t)
	withUnserved := sign(t, f.o, f.room, 3, f.clock, rt0, ent(f.o, rt0, time.Time{}, "alpha"), ent(unserved, f.clock, time.Time{}, "u"))
	cutBack := sign(t, f.o, f.room, 3, f.clock, rt0.Add(-time.Second), ent(f.o, rt0, time.Time{}, "alpha"))
	other := sign(t, f.o, f.room, 1, rt0, rt0, ent(f.o, rt0, time.Time{}, "solo"))
	tampered := bytes.Replace(rev2, []byte(`"beta"`), []byte(`"bete"`), 1)
	notCanonical := append([]byte(" "), rev2...)
	ahead := sign(t, f.o, f.room, 3, f.clock.Add(time.Hour), rt0, ent(f.o, rt0, time.Time{}, "alpha"))
	elsewhere := sign(t, f.o, ids.Room(f.o.ID(), ids.NamedSlot("elsewhere")), 1, f.clock, f.clock, ent(f.o, f.clock, time.Time{}, "alpha"))

	for _, c := range []struct {
		name string
		path string // "" is the record's own
		b    []byte
		code int
	}{
		{"rev below the floor", "", rev1, 200}, // the same record again is no change
		{"an instance not served", "", withUnserved, 403},
		{"cut moving back", "", cutBack, 409},
		{"equal rev, other content", "", other, 409},
		{"a tampered record", "", tampered, 403},
		{"not canonical", "/v1/rooms/" + f.room, notCanonical, 400},
		{"time ahead of the clock", "", ahead, 400},
		{"another room's path", "/v1/rooms/" + f.room, elsewhere, 400},
		{"over 16 KiB", "/v1/rooms/" + f.room, bytes.Repeat([]byte(" "), identity.MaxRecordBytes+1), 413},
	} {
		t.Run(c.name, func(t *testing.T) {
			var a answer
			if c.path == "" {
				a = f.put(f.o, c.b)
			} else {
				a = do(t, f.s, who(f.o), "PUT", c.path, c.b)
			}
			if a.code != c.code {
				t.Fatalf("put = %d %s, want %d", a.code, a.body, c.code)
			}
			if g := do(t, f.s, who(f.o), "GET", "/v1/rooms/"+f.room, nil); !bytes.Equal(g.body, rev1) {
				t.Fatal("a refused write changed the record")
			}
		})
	}
	f.mustPut(f.o, rev2)
	if a := f.put(f.o, rev1); a.code != 409 {
		t.Fatalf("an older rev = %d %s", a.code, a.body)
	}
	if f.s.equalRev.Load() != 1 {
		t.Fatalf("equal-rev count = %d", f.s.equalRev.Load())
	}
}

// TestBackdatedSpanRefused: a new span of another instance must start
// inside the server's clock skew; the owner may date its own entry back
// to cut, and an unchanged span of another instance stays as it was.
func TestBackdatedSpanRefused(t *testing.T) {
	f := newRFix(t, nil)
	f.clock = rt0.Add(time.Hour)
	// m's entry dated an hour back: refused.
	back := sign(t, f.o, f.room, 1, f.clock, rt0, ent(f.o, rt0, time.Time{}, "alpha"), ent(f.m, rt0, time.Time{}, "beta"))
	if a := f.put(f.o, back); a.code != 400 || !strings.Contains(string(a.body), "skew") {
		t.Fatalf("backdated entry = %d %s", a.code, a.body)
	}
	// The owner's own entry from cut, m from now: accepted.
	now := f.clock
	ok := sign(t, f.o, f.room, 1, now, rt0, ent(f.o, rt0, time.Time{}, "alpha"), ent(f.m, now, time.Time{}, "beta"))
	f.mustPut(f.o, ok)
	// Later, m keeps its span, and a new agent of m dated back is refused.
	f.clock = now.Add(time.Hour)
	me := ent(f.m, now, time.Time{}, "beta")
	me.Agents = append(me.Agents, identity.PartySpan{Name: "gamma", Span: identity.Span{Since: now.Add(time.Minute)}})
	late := sign(t, f.o, f.room, 2, f.clock, rt0, ent(f.o, rt0, time.Time{}, "alpha"), me)
	if a := f.put(f.o, late); a.code != 400 {
		t.Fatalf("backdated agent = %d %s", a.code, a.body)
	}
	me.Agents[1].Since = f.clock
	f.mustPut(f.o, sign(t, f.o, f.room, 2, f.clock, rt0, ent(f.o, rt0, time.Time{}, "alpha"), me))
}

// TestRaisedCutKeepsAMembersPlace: a cut the owner raised, put an hour
// later, is taken; the rows before it go, and a member still reads what was
// posted between the cut and the put, under the same epoch.
func TestRaisedCutKeepsAMembersPlace(t *testing.T) {
	f := newRFix(t, nil)
	f.mustPut(f.o, f.shared(1, rt0))
	epoch := f.epochOf(f.m)
	alpha := agentP(f.o, "alpha")
	f.clock = rt0.Add(time.Minute)
	f.mustPost(f.o, f.msg(f.o, f.room, alpha, nil, nil))
	cut := rt0.Add(2 * time.Minute)
	f.clock = cut.Add(time.Second)
	between := f.msg(f.o, f.room, alpha, nil, nil)
	f.mustPost(f.o, between)
	f.clock = rt0.Add(time.Hour)
	f.mustPut(f.o, sign(t, f.o, f.room, 2, f.clock, cut, ent(f.o, cut, time.Time{}, "alpha", "op@example.com"), ent(f.m, cut, time.Time{}, "beta")))
	for _, who := range []*identity.Identity{f.o, f.m} {
		if p := f.page(who, f.room); len(p.Messages) != 1 || p.Messages[0].ID != between.ID {
			t.Fatalf("reads %+v", p.Messages)
		}
	}
	if got := f.epochOf(f.m); got != epoch {
		t.Fatalf("epoch %d, was %d", got, epoch)
	}
	// A span that starts at neither the cut nor now is still refused.
	f.clock = f.clock.Add(time.Hour)
	if a := f.put(f.o, sign(t, f.o, f.room, 3, f.clock, cut, ent(f.o, cut, time.Time{}, "alpha"), ent(f.m, cut.Add(time.Second), time.Time{}, "beta"))); a.code != 400 {
		t.Fatalf("a moved span = %d %s", a.code, a.body)
	}
}

// TestSystemRow (2.4): the owner's system party posts in a room with no
// other open instance; not in a shared room, and never a member's.
func TestSystemRow(t *testing.T) {
	f := newRFix(t, nil)
	solo := ids.Room(f.o.ID(), ids.NamedSlot("solo"))
	f.mustPut(f.o, sign(t, f.o, solo, 1, rt0, rt0, ent(f.o, rt0, time.Time{}, "alpha")))
	sys := ids.Party{Kind: ids.KindSystem, Instance: f.o.ID()}.String()
	if a := f.post(f.o, f.msg(f.o, solo, sys, nil, nil)); a.code != 200 {
		t.Fatalf("system row, unshared = %d %s", a.code, a.body)
	}
	f.mustPut(f.o, f.shared(1, rt0))
	if a := f.post(f.o, f.msg(f.o, f.room, sys, nil, nil)); a.code != 403 {
		t.Fatalf("system row, shared = %d %s", a.code, a.body)
	}
	msys := ids.Party{Kind: ids.KindSystem, Instance: f.m.ID()}.String()
	if a := f.post(f.m, f.msg(f.m, f.room, msys, nil, nil)); a.code != 403 {
		t.Fatalf("a member's system row = %d %s", a.code, a.body)
	}
}

// TestPostChecks: a post names open parties only, is signed by the
// caller's pinned key, and is dated inside the skew and not before cut.
func TestPostChecks(t *testing.T) {
	f := newRFix(t, nil)
	f.mustPut(f.o, f.shared(1, rt0))
	f.clock = rt0.Add(time.Minute)
	beta := agentP(f.m, "beta")
	for _, c := range []struct {
		name string
		m    func() msgstore.Message
		code int
	}{
		{"an addressee with no span", func() msgstore.Message { return f.msg(f.m, f.room, beta, []string{agentP(f.o, "nobody")}, nil) }, 403},
		{"an addressee of an instance with no entry", func() msgstore.Message { return f.msg(f.m, f.room, beta, []string{agentP(f.x, "eps")}, nil) }, 403},
		{"a sender with no span", func() msgstore.Message { return f.msg(f.m, f.room, agentP(f.m, "zeta"), nil, nil) }, 403},
		{"a sender of another instance", func() msgstore.Message { return f.msg(f.o, f.room, beta, nil, nil) }, 403},
		{"another's agent not pending", func() msgstore.Message {
			return f.msg(f.m, f.room, beta, nil, map[string]string{agentP(f.o, "alpha"): msgstore.StateDelivered})
		}, 400},
		{"a bad signature", func() msgstore.Message {
			m := f.msg(f.m, f.room, beta, nil, nil)
			m.Sig = f.o.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, Kind: m.Kind, Time: m.Time, Text: m.Text})
			return m
		}, 403},
		{"dated outside the skew", func() msgstore.Message {
			f.clock = rt0.Add(time.Hour)
			defer func() { f.clock = rt0.Add(time.Minute) }()
			return f.msg(f.m, f.room, beta, nil, nil)
		}, 400},
		{"a tier is information", func() msgstore.Message {
			m := f.msg(f.m, f.room, beta, nil, nil)
			m.Tier = "operator"
			m.Sig = f.m.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text})
			return m
		}, 200},
	} {
		t.Run(c.name, func(t *testing.T) {
			if a := f.post(f.m, c.m()); a.code != c.code {
				t.Fatalf("post = %d %s, want %d", a.code, a.body, c.code)
			}
		})
	}
	// Before cut: a record whose cut is after the row's time.
	f.clock = rt0.Add(2 * time.Minute)
	old := f.msg(f.m, f.room, beta, nil, nil)
	f.clock = rt0.Add(3 * time.Minute)
	f.mustPut(f.o, sign(t, f.o, f.room, 2, f.clock, f.clock, ent(f.o, f.clock, time.Time{}, "alpha"), ent(f.m, f.clock, time.Time{}, "beta")))
	if a := f.post(f.m, old); a.code != 400 {
		t.Fatalf("a row before cut = %d %s", a.code, a.body)
	}
}

// TestImportedRows (2.4): only the owner imports, from a party with a span
// that holds the row's time, signed in the import form.
func TestImportedRows(t *testing.T) {
	f := newRFix(t, nil)
	f.clock = rt0.Add(48 * time.Hour)
	f.mustPut(f.o, sign(t, f.o, f.room, 1, f.clock, rt0, ent(f.o, rt0, time.Time{}, "alpha", "op@example.com"),
		ent(f.m, f.clock, time.Time{}, "beta")))
	imp := func(by *identity.Identity, from string, at time.Time) msgstore.Message {
		f.seq++
		m := msgstore.Message{ID: msgID(by.ID(), f.seq), Room: f.room, From: from, Text: "old", Time: at, Imported: true}
		m.Sig = by.SignImport(identity.ImportFields{ID: m.ID, Room: m.Room, From: m.From, Time: m.Time, Text: m.Text})
		return m
	}
	if a := f.post(f.o, imp(f.o, userP(f.o, "op@example.com"), rt0.Add(time.Hour))); a.code != 200 {
		t.Fatalf("import = %d %s", a.code, a.body)
	}
	if a := f.post(f.m, imp(f.m, agentP(f.m, "beta"), f.clock)); a.code != 403 {
		t.Fatalf("a member's import = %d %s", a.code, a.body)
	}
	if a := f.post(f.o, imp(f.o, userP(f.o, "op@example.com"), rt0.Add(-time.Hour))); a.code != 400 {
		t.Fatalf("an import before cut = %d %s", a.code, a.body)
	}
	if a := f.post(f.o, imp(f.o, agentP(f.o, "nobody"), rt0.Add(time.Hour))); a.code != 403 {
		t.Fatalf("an import from no span = %d %s", a.code, a.body)
	}
}

// TestTombstoneAndReopen: a tombstone drops the room's rows, refuses
// posts, and is what a member removed by it is served; a reopen at a
// higher rev, its cut not below the tombstone's, shows no old row.
func TestTombstoneAndReopen(t *testing.T) {
	f := newRFix(t, nil)
	f.mustPut(f.o, f.shared(1, rt0))
	f.clock = rt0.Add(time.Minute)
	f.mustPost(f.m, f.msg(f.m, f.room, agentP(f.m, "beta"), nil, nil))
	f.clock = rt0.Add(2 * time.Minute)
	tomb := tombstone(t, f.o, f.room, 2, f.clock)
	f.mustPut(f.o, tomb)
	if has, _ := f.s.tenant(f.o.ID()).store.HasRoom(f.room); has {
		t.Fatal("the rows survived the tombstone")
	}
	if a := f.post(f.o, f.msg(f.o, f.room, agentP(f.o, "alpha"), nil, nil)); a.code != 410 || a.word() != WordDeleted {
		t.Fatalf("post to a tombstone = %d %s", a.code, a.body)
	}
	if a := do(t, f.s, who(f.m), "GET", "/v1/rooms/"+f.room, nil); a.code != 200 || !bytes.Equal(a.body, tomb) {
		t.Fatalf("a removed member gets %d %s", a.code, a.body)
	}
	if got, _ := f.history(f.m, f.room); len(got) != 0 {
		t.Fatalf("a removed member reads %q", got)
	}
	if l, _ := f.list(f.o, f.o, ""); len(l.Rooms) != 1 || l.Rooms[0].Rev != 2 {
		t.Fatalf("the owner lists %+v", l)
	}
	// A reopen whose cut is below the tombstone's is refused.
	f.clock = rt0.Add(3 * time.Minute)
	if a := f.put(f.o, f.shared(3, rt0)); a.code != 400 && a.code != 409 {
		t.Fatalf("a reopen below the tombstone's cut = %d %s", a.code, a.body)
	}
	reopen := sign(t, f.o, f.room, 3, f.clock, f.clock, ent(f.o, f.clock, time.Time{}, "alpha"), ent(f.m, f.clock, time.Time{}, "beta"))
	f.mustPut(f.o, reopen)
	if got, _ := f.history(f.o, f.room); len(got) != 0 {
		t.Fatalf("old rows after a reopen: %q", got)
	}
	if a := do(t, f.s, who(f.m), "GET", "/v1/rooms/"+f.room, nil); !bytes.Equal(a.body, reopen) {
		t.Fatalf("the member after a reopen gets %s", a.body)
	}
}

// TestRaisedCut (3.1): rows before a raised cut are deleted, into the rows
// or past every one (a record made again after lost state); the room
// keeps its numbers.
func TestRaisedCut(t *testing.T) {
	f := newRFix(t, nil)
	f.mustPut(f.o, f.shared(1, rt0))
	for i := 1; i <= 3; i++ {
		f.clock = rt0.Add(time.Duration(i) * time.Minute)
		f.mustPost(f.o, f.msg(f.o, f.room, agentP(f.o, "alpha"), nil, nil))
	}
	// Into the rows: the first is hidden from everyone.
	cut := rt0.Add(150 * time.Second)
	f.clock = rt0.Add(4 * time.Minute)
	f.mustPut(f.o, sign(t, f.o, f.room, 2, f.clock, cut, ent(f.o, cut, time.Time{}, "alpha"), ent(f.m, cut, time.Time{}, "beta")))
	if got, _ := f.history(f.o, f.room); len(got) != 1 {
		t.Fatalf("after a cut into the rows: %q", got)
	}
	st := f.s.tenant(f.o.ID()).store
	if rows, _, _ := st.Page(f.room, 0, 0, 0); len(rows) != 1 {
		t.Fatalf("the store keeps %d rows after a cut into them", len(rows))
	}
	// Past every row: they are deleted, and the next row is numbered on.
	f.clock = rt0.Add(5 * time.Minute)
	f.mustPut(f.o, sign(t, f.o, f.room, 3, f.clock, f.clock, ent(f.o, f.clock, time.Time{}, "alpha")))
	if rows, _, _ := st.Page(f.room, 0, 0, 0); len(rows) != 0 {
		t.Fatalf("the store keeps %d rows before a raised cut", len(rows))
	}
	if top, _ := st.Top(f.room); top != 3 {
		t.Fatalf("top = %d", top)
	}
}

// TestRoomListPages: the list is triples only, at most 256 a page, in id
// order, far below MaxResponse, and pages on from the last id.
func TestRoomListPages(t *testing.T) {
	q := DefaultQuota
	q.Rooms = MaxLiveRecords
	f := newRFix(t, nil)
	f.start(map[string]Quota{f.o.ID(): q})
	const n = MaxRoomList + 40
	for i := 0; i < n; i++ {
		id := ids.Room(f.o.ID(), ids.NamedSlot(fmt.Sprintf("r%d", i)))
		f.mustPut(f.o, sign(t, f.o, id, ids2rev(i), f.clock, f.clock, ent(f.o, f.clock, time.Time{}, "alpha"), ent(f.m, f.clock, time.Time{}, "beta")))
	}
	first, a := f.list(f.m, f.o, "")
	if a.code != 200 || len(first.Rooms) != MaxRoomList || !first.More {
		t.Fatalf("first page = %d rooms, more %v", len(first.Rooms), first.More)
	}
	if len(a.body) > MaxResponse/8 {
		t.Fatalf("a full page is %d bytes", len(a.body))
	}
	for i := 1; i < len(first.Rooms); i++ {
		if first.Rooms[i-1].ID >= first.Rooms[i].ID {
			t.Fatal("the list is not in id order")
		}
	}
	second, _ := f.list(f.m, f.o, first.Rooms[len(first.Rooms)-1].ID)
	if len(second.Rooms) != n-MaxRoomList || second.More {
		t.Fatalf("second page = %d rooms, more %v", len(second.Rooms), second.More)
	}
	// The query is strict.
	for _, q := range []string{"", "?owner=nope", "?owner=" + f.o.ID() + "&owner=" + f.o.ID(), "?owner=" + f.o.ID() + "&after=" + ids.Room(f.m.ID(), "x"), "?owner=" + f.o.ID() + "&x=1"} {
		if a := do(t, f.s, who(f.o), "GET", "/v1/rooms"+q, nil); a.code != 400 {
			t.Errorf("list %q = %d", q, a.code)
		}
	}
}

func ids2rev(i int) uint64 { return uint64(i%5 + 1) }

// TestProtocolHeader: every call carries protocol 3; another value or
// none is refused with 426 and the shared words, hello included.
func TestProtocolHeader(t *testing.T) {
	s := handlerServer(t)
	for _, c := range []struct {
		name   string
		header []string
		code   int
		caller string
	}{
		{"none (protocol 1)", nil, 426, "caller 1"},
		{"protocol 1", []string{"1"}, 426, "caller 1"},
		{"protocol 2", []string{"2"}, 426, "caller 2"},
		{"protocol 4", []string{"4"}, 426, "caller 4"},
		{"not a number", []string{"two"}, 426, "caller 0"},
		{"twice", []string{"3", "3"}, 426, "caller 0"},
		{"protocol 3", []string{"3"}, 200, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, path := range []string{"/v1/hello", "/v1/rooms?owner=" + inst} {
				req := httptest.NewRequest("GET", path, nil)
				for _, h := range c.header {
					req.Header.Add(ProtocolHeader, h)
				}
				req = req.WithContext(context.WithValue(req.Context(), callerKey{}, *local))
				rec := httptest.NewRecorder()
				s.Handler().ServeHTTP(rec, req)
				if rec.Code != c.code {
					t.Fatalf("%s = %d %s", path, rec.Code, rec.Body)
				}
				if c.code == 426 {
					var e ErrorAnswer
					_ = json.Unmarshal(rec.Body.Bytes(), &e)
					want := "chat: this server speaks protocol 3 and the " + c.caller + ": run the chat server on a hub of this version, and upgrade every instance of that hub together"
					if e.Error != WordProtocol || e.Detail != want {
						t.Fatalf("%s = %s", path, rec.Body)
					}
				}
			}
		})
	}
}

// TestUnpinnedKeyCounted: a handshake with a key no pin lists fails
// and is counted; the last 16 keys are kept, newest first; a pinned key is
// not counted. The handshake check is called directly, so no dial can
// race it; one real handshake shows the server wires it.
func TestUnpinnedKeyCounted(t *testing.T) {
	srvID, a := newIdentity(t), newIdentity(t)
	rk := &refusedKeys{}
	conf, err := serverTLSConfig(srvID, staticPins{a.Pin()}, rk.add)
	if err != nil {
		t.Fatal(err)
	}
	verify := func(id *identity.Identity) error {
		cert, err := id.TLSCertificate()
		if err != nil {
			t.Fatal(err)
		}
		leaf, err := x509.ParseCertificate(cert.Certificate[0])
		if err != nil {
			t.Fatal(err)
		}
		return conf.VerifyConnection(tls.ConnectionState{PeerCertificates: []*x509.Certificate{leaf}})
	}
	if err := verify(a); err != nil {
		t.Fatalf("a pinned key: %v", err)
	}
	strangers := make([]*identity.Identity, MaxRefusedKeys+1)
	for i := range strangers {
		strangers[i] = newIdentity(t)
		for range 2 {
			if verify(strangers[i]) == nil {
				t.Fatal("an unpinned key passed")
			}
		}
	}
	l := rk.list()
	if len(l) != MaxRefusedKeys || l[0].Count != 2 || l[0].Key != keyDigest(strangers[MaxRefusedKeys].PublicKey()) {
		t.Fatalf("refused %+v", l)
	}
	for _, k := range l {
		if k.Key == keyDigest(strangers[0].PublicKey()) || k.Key == keyDigest(a.PublicKey()) {
			t.Fatal("the oldest of 17 refused keys, or the pinned key, is kept")
		}
	}
	refusedOnce(t, startCentral(t, srvID, nil, a.Pin()), newIdentity(t))
}

func keyDigest(k ed25519.PublicKey) string {
	var rk refusedKeys
	rk.add(k)
	return rk.list()[0].Key
}

// TestStatusSupervisorOnly: GET /v1/status answers the supervising
// instance on the Unix listener, and nobody else: not that instance over
// another listener, not another instance on the Unix listener.
func TestStatusSupervisorOnly(t *testing.T) {
	f := startKeyed(t, false)
	if st := statusOf(t, f); st.Refused == nil {
		t.Fatalf("status = %+v", st)
	}
	if a := do(t, f.srv, &Caller{Instance: f.sup.ID(), Key: f.sup.PublicKey()}, "GET", "/v1/status", nil); a.code != 404 {
		t.Fatalf("status not over the Unix listener = %d", a.code)
	}
	if a := do(t, f.srv, &Caller{Instance: other, Unix: true}, "GET", "/v1/status", nil); a.code == 200 {
		t.Fatalf("status for another instance = %d", a.code)
	}
}

// TestLocalRecords: a local server verifies its instance's records and
// posts with the supervising key, and keeps them in the store it was given.
func TestLocalRecords(t *testing.T) {
	f := startKeyed(t, false)
	id := f.sup
	room := ids.Room(id.ID(), ids.DirectSlot("alpha", "op@example.com"))
	now := time.Now().UTC()
	b := sign(t, id, room, 1, now, now, ent(id, now, time.Time{}, "alpha", "op@example.com"))
	if code, body := f.ask(t, "PUT", "/v1/rooms/"+room, b); code != 200 {
		t.Fatalf("put = %d %s", code, body)
	}
	// A record whose signature does not verify with that key is refused.
	bad := bytes.Replace(b, []byte(`"rev":1`), []byte(`"rev":2`), 1)
	if code, body := f.ask(t, "PUT", "/v1/rooms/"+room, bad); code != 403 {
		t.Fatalf("a record that does not verify = %d %s", code, body)
	}
	m := msgstore.Message{ID: msgID(id.ID(), 1), Room: room, From: "user:" + id.ID() + "/op@example.com",
		Kind: msgstore.KindMsg, Text: "hello", Time: now}
	m.Sig = id.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, Kind: m.Kind, Time: m.Time, Text: m.Text})
	mb, _ := json.Marshal(m)
	if code, body := f.ask(t, "POST", postPath(room), mb); code != 200 {
		t.Fatalf("post = %d %s", code, body)
	}
	if code, body := f.ask(t, "GET", postPath(room), nil); code != 200 || !strings.Contains(body, `"hello"`) {
		t.Fatalf("history = %d %s", code, body)
	}
	if ents, err := os.ReadDir(f.storeRoot); err != nil || len(ents) == 0 {
		t.Fatalf("store: %v %v", ents, err)
	}
}

// TestRecordRacesPost: a record change and a post run under the owner's
// lock. A PUT that closes the member's span starts after the post's checks
// and before its store write (testHookPostChecked): it must not answer
// until the post is stored, and the post stored is one checked against a
// record in which the member was open. Without the lock the PUT answers in
// between and this test fails.
func TestRecordRacesPost(t *testing.T) {
	f := newRFix(t, nil)
	f.mustPut(f.o, f.shared(1, rt0))
	f.clock = rt0.Add(time.Minute)
	closing := sign(t, f.o, f.room, 2, f.clock, rt0, ent(f.o, rt0, time.Time{}, "alpha", "op@example.com"), ent(f.m, rt0, f.clock, "beta"))
	putDone := make(chan answer, 1)
	between := false
	testHookPostChecked = func(*tenant) {
		testHookPostChecked = nil
		go func() { putDone <- f.put(f.o, closing) }()
		select {
		case <-putDone:
			between = true
		case <-time.After(500 * time.Millisecond):
		}
	}
	t.Cleanup(func() { testHookPostChecked = nil })
	f.mustPost(f.m, f.msg(f.m, f.room, agentP(f.m, "beta"), nil, nil))
	if between {
		t.Fatal("a record write answered between a post's checks and its store write")
	}
	if a := <-putDone; a.code != 200 {
		t.Fatalf("put = %d %s", a.code, a.body)
	}
	if a := f.post(f.m, f.msg(f.m, f.room, agentP(f.m, "beta"), nil, nil)); a.code != 403 {
		t.Fatalf("a post after the span closed = %d %s", a.code, a.body)
	}
}
