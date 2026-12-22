package chatserver

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
)

// matrix builds the room of the authorisation matrix (design 3.1):
//
//	rev 1 at +0:  o (alpha, op@example.com), m (beta), p (gamma), cut +0
//	rows +1m o "own", +2m m "member", +3m p "past"
//	rev 2 at +4m: p's span closes at +4m; l (delta) joins at +4m
//	rows +5m m "late", to l's delta
//	rev 3 at +6m: o adds the agent omega; p is still served rev 2
//
// It answers the three records as signed.
func matrix(t *testing.T, f *rfix) (rev1, rev2, rev3 []byte) {
	t.Helper()
	t4 := rt0.Add(4 * time.Minute)
	oe := ent(f.o, rt0, time.Time{}, "alpha", "op@example.com")
	rev1 = sign(t, f.o, f.room, 1, rt0, rt0, oe, ent(f.m, rt0, time.Time{}, "beta"), ent(f.p, rt0, time.Time{}, "gamma"))
	f.mustPut(f.o, rev1)

	f.clock = rt0.Add(time.Minute)
	own := f.msg(f.o, f.room, userP(f.o, "op@example.com"), []string{agentP(f.m, "beta")},
		map[string]string{agentP(f.m, "beta"): msgstore.StatePending})
	own.Text = "own"
	own.Sig = f.o.SignMessage(identity.MessageFields{ID: own.ID, Room: own.Room, From: own.From, To: own.To, Kind: own.Kind, Time: own.Time, Text: own.Text})
	f.mustPost(f.o, own)
	f.clock = rt0.Add(2 * time.Minute)
	f.mustPost(f.m, f.text(f.m, "member", agentP(f.m, "beta"), map[string]string{agentP(f.o, "alpha"): msgstore.StatePending}))
	f.clock = rt0.Add(3 * time.Minute)
	f.mustPost(f.p, f.text(f.p, "past", agentP(f.p, "gamma"), nil))

	f.clock = t4
	rev2 = sign(t, f.o, f.room, 2, t4, rt0, oe, ent(f.m, rt0, time.Time{}, "beta"), ent(f.p, rt0, t4, "gamma"),
		ent(f.l, t4, time.Time{}, "delta"))
	f.mustPut(f.o, rev2)
	f.clock = rt0.Add(5 * time.Minute)
	f.mustPost(f.m, f.text(f.m, "late", agentP(f.m, "beta"), map[string]string{agentP(f.l, "delta"): msgstore.StatePending}))

	t6 := rt0.Add(6 * time.Minute)
	f.clock = t6
	oe3 := oe
	oe3.Agents = append(slices.Clone(oe.Agents), identity.PartySpan{Name: "omega", Span: identity.Span{Since: t6}})
	rev3 = sign(t, f.o, f.room, 3, t6, rt0, oe3, ent(f.m, rt0, time.Time{}, "beta"), ent(f.p, rt0, t4, "gamma"),
		ent(f.l, t4, time.Time{}, "delta"))
	f.mustPut(f.o, rev3)
	f.clock = rt0.Add(7 * time.Minute)
	return rev1, rev2, rev3
}

// text is a message with the given text.
func (f *rfix) text(by *identity.Identity, text, from string, states map[string]string) msgstore.Message {
	m := f.msg(by, f.room, from, nil, states)
	m.Text = text
	m.Sig = by.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind, Time: m.Time, Text: m.Text})
	return m
}

// TestMatrix: every cell of the authorisation matrix of design 3.1, with
// records required. The subtests are named route/caller.
func TestMatrix(t *testing.T) {
	f := newRFix(t, nil)
	_, rev2, rev3 := matrix(t, f)
	o, m, p, l, x := f.o, f.m, f.p, f.l, f.x
	tri := func(b []byte, rev uint64) RoomTriple { return RoomTriple{ID: f.room, Rev: rev, Hash: digest(t, b)} }

	// GET /v1/rooms?owner=
	for _, c := range []struct {
		name string
		by   *identity.Identity
		want []RoomTriple
	}{
		{"list/owner", o, []RoomTriple{tri(rev3, 3)}},
		{"list/member", m, []RoomTriple{tri(rev3, 3)}},
		{"list/member-late", l, []RoomTriple{tri(rev3, 3)}},
		{"list/past", p, []RoomTriple{tri(rev2, 2)}},
		{"list/none", x, []RoomTriple{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, a := f.list(c.by, o, "")
			for i := range got.Rooms {
				if got.Rooms[i].Epoch == 0 {
					t.Fatalf("a triple with no epoch: %s", a.body)
				}
				got.Rooms[i].Epoch = 0 // TestEpochs
			}
			if a.code != 200 || !slices.Equal(got.Rooms, c.want) || got.More {
				t.Fatalf("list = %d %s, want %+v", a.code, a.body, c.want)
			}
		})
	}

	// GET /v1/rooms/{id}
	for _, c := range []struct {
		name string
		by   *identity.Identity
		want []byte // nil: 404
	}{
		{"get/owner", o, rev3},
		{"get/member", m, rev3},
		{"get/member-late", l, rev3},
		{"get/past", p, rev2},
		{"get/none", x, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := do(t, f.s, who(c.by), "GET", "/v1/rooms/"+f.room, nil)
			if c.want == nil {
				if a.code != 404 {
					t.Fatalf("get = %d %s", a.code, a.body)
				}
				return
			}
			if a.code != 200 || !bytes.Equal(a.body, c.want) {
				t.Fatalf("get = %d %s", a.code, a.body)
			}
		})
	}

	// PUT /v1/rooms/{id}: the owner only. The others send the owner's own
	// signed next record.
	t.Run("put/member", func(t *testing.T) { putRefused(t, f, m) })
	t.Run("put/member-late", func(t *testing.T) { putRefused(t, f, l) })
	t.Run("put/past", func(t *testing.T) { putRefused(t, f, p) })
	t.Run("put/none", func(t *testing.T) { putRefused(t, f, x) })

	// POST messages
	t.Run("post/owner", func(t *testing.T) {
		if a := f.post(o, f.text(o, "owner posts", agentP(o, "alpha"), nil)); a.code != 200 {
			t.Fatalf("post = %d %s", a.code, a.body)
		}
	})
	t.Run("post/member", func(t *testing.T) {
		if a := f.post(m, f.text(m, "member posts", agentP(m, "beta"), nil)); a.code != 200 {
			t.Fatalf("post = %d %s", a.code, a.body)
		}
	})
	t.Run("post/member-late", func(t *testing.T) {
		if a := f.post(l, f.text(l, "late posts", agentP(l, "delta"), nil)); a.code != 200 {
			t.Fatalf("post = %d %s", a.code, a.body)
		}
	})
	t.Run("post/past", func(t *testing.T) {
		if a := f.post(p, f.text(p, "past posts", agentP(p, "gamma"), nil)); a.code != 403 {
			t.Fatalf("post = %d %s", a.code, a.body)
		}
	})
	t.Run("post/none", func(t *testing.T) {
		if a := f.post(x, f.text(x, "stranger posts", agentP(x, "eps"), nil)); a.code != 404 {
			t.Fatalf("post = %d %s", a.code, a.body)
		}
	})

	// GET messages: the owner from cut, a member from its since, a past
	// member inside its span.
	all := []string{"own", "member", "past", "late", "owner posts", "member posts", "late posts"}
	for _, c := range []struct {
		name string
		by   *identity.Identity
		want []string // nil: 404
	}{
		{"history/owner", o, all},
		{"history/member", m, all},
		{"history/member-late", l, []string{"late", "owner posts", "member posts", "late posts"}},
		{"history/past", p, []string{"own", "member", "past"}},
		{"history/none", x, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, a := f.history(c.by, f.room)
			if c.want == nil {
				if a.code != 404 {
					t.Fatalf("history = %d %s", a.code, a.body)
				}
				return
			}
			if !slices.Equal(got, c.want) {
				t.Fatalf("history = %q, want %q", got, c.want)
			}
		})
	}

	// A late member's numbers start after its bound, and its summary counts
	// only the rows it reads (S4).
	t.Run("history/member-late-numbers", func(t *testing.T) {
		a := do(t, f.s, who(l), "GET", postPath(f.room), nil)
		var pg Page
		if json.Unmarshal(a.body, &pg) != nil || len(pg.Messages) != 4 {
			t.Fatalf("history = %d %s", a.code, a.body)
		}
		for i, msg := range pg.Messages {
			if msg.Seq != uint64(i+1) {
				t.Fatalf("row %d is numbered %d", i, msg.Seq)
			}
		}
		// Its cursor reads on from its own numbers.
		a = do(t, f.s, who(l), "GET", postPath(f.room)+"?after=2", nil)
		if json.Unmarshal(a.body, &pg) != nil || len(pg.Messages) != 2 || pg.Messages[0].Text != "member posts" {
			t.Fatalf("history after 2 = %d %s", a.code, a.body)
		}
		a = do(t, f.s, who(l), "GET", postPath(f.room)+"?before=2", nil)
		if json.Unmarshal(a.body, &pg) != nil || len(pg.Messages) != 1 || pg.Messages[0].Text != "late" || pg.More {
			t.Fatalf("history before 2 = %d %s", a.code, a.body)
		}
	})
	t.Run("summary/member-late-unread", func(t *testing.T) {
		a := do(t, f.s, who(l), "POST", "/v1/summary", SummaryRequest{Reader: agentP(l, "delta"), Rooms: []string{f.room}})
		var sa SummaryAnswer
		_ = json.Unmarshal(a.body, &sa)
		sum := sa.Rooms[f.room]
		if sum.Unread != 3 || len(sum.OtherSinceOwn) != 0 || sum.LastOwn == nil {
			t.Fatalf("summary = %s", a.body)
		}
	})

	// POST marks: read marks of an open party of the caller.
	page := func() []msgstore.Message {
		a := do(t, f.s, who(o), "GET", postPath(f.room), nil)
		var pg Page
		_ = json.Unmarshal(a.body, &pg)
		return pg.Messages
	}
	msgs := page()
	last := msgs[len(msgs)-1].ID
	mark := func(by *identity.Identity, mk Mark) answer {
		return do(t, f.s, who(by), "POST", "/v1/rooms/"+f.room+"/marks", mk)
	}
	for _, c := range []struct {
		name string
		by   *identity.Identity
		mk   Mark
		code int
	}{
		{"mark-read/owner", o, Mark{Kind: MarkRead, Reader: userP(o, "op@example.com"), Upto: last}, 200},
		{"mark-read/member", m, Mark{Kind: MarkRead, Reader: agentP(m, "beta"), Upto: last}, 200},
		{"mark-read/member-not-open-party", m, Mark{Kind: MarkRead, Reader: agentP(m, "zeta"), Upto: last}, 403},
		{"mark-read/member-other-instance-party", m, Mark{Kind: MarkRead, Reader: agentP(o, "alpha"), Upto: last}, 403},
		{"mark-read/member-late", l, Mark{Kind: MarkRead, Reader: agentP(l, "delta"), Upto: last}, 200},
		{"mark-read/member-late-before-bound", l, Mark{Kind: MarkRead, Reader: agentP(l, "delta"), Upto: msgs[1].ID}, 400},
		{"mark-read/past", p, Mark{Kind: MarkRead, Reader: agentP(p, "gamma"), Upto: last}, 403},
		{"mark-read/none", x, Mark{Kind: MarkRead, Reader: agentP(x, "eps"), Upto: last}, 404},
		// "member" (m's row) addresses o's alpha; "own" (o's row) m's beta.
		{"mark-delivery/owner", o, Mark{Kind: MarkDelivery, ID: msgs[1].ID, Party: agentP(o, "alpha"), State: msgstore.StateDelivered}, 200},
		{"mark-delivery/owner-row-not-addressed", o, Mark{Kind: MarkDelivery, ID: msgs[0].ID, Party: agentP(o, "alpha"), State: msgstore.StateDelivered}, 400},
		{"mark-delivery/member", m, Mark{Kind: MarkDelivery, ID: msgs[0].ID, Party: agentP(m, "beta"), State: msgstore.StateDelivered}, 200},
		{"mark-delivery/member-other-instance-agent", m, Mark{Kind: MarkDelivery, ID: msgs[1].ID, Party: agentP(o, "alpha"), State: msgstore.StateFailed}, 403},
		{"mark-delivery/member-late", l, Mark{Kind: MarkDelivery, ID: msgs[3].ID, Party: agentP(l, "delta"), State: msgstore.StateDelivered}, 200},
		{"mark-delivery/member-late-before-bound", l, Mark{Kind: MarkDelivery, ID: msgs[0].ID, Party: agentP(l, "delta"), State: msgstore.StateDelivered}, 400},
		{"mark-delivery/past", p, Mark{Kind: MarkDelivery, ID: msgs[2].ID, Party: agentP(p, "gamma"), State: msgstore.StateDelivered}, 403},
		{"mark-delivery/none", x, Mark{Kind: MarkDelivery, ID: msgs[0].ID, Party: agentP(x, "eps"), State: msgstore.StateDelivered}, 404},
	} {
		t.Run(c.name, func(t *testing.T) {
			if a := mark(c.by, c.mk); a.code != c.code {
				t.Fatalf("mark = %d %s, want %d", a.code, a.body, c.code)
			}
		})
	}

	// POST /v1/summary: rooms of any owner; one with no open span of the
	// caller is left out.
	for _, c := range []struct {
		name   string
		by     *identity.Identity
		reader string
		in     bool
	}{
		{"summary/owner", o, userP(o, "op@example.com"), true},
		{"summary/member", m, agentP(m, "beta"), true},
		{"summary/past", p, agentP(p, "gamma"), false},
		{"summary/none", x, agentP(x, "eps"), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := do(t, f.s, who(c.by), "POST", "/v1/summary", SummaryRequest{Reader: c.reader, Rooms: []string{f.room}})
			var sa SummaryAnswer
			if a.code != 200 || json.Unmarshal(a.body, &sa) != nil {
				t.Fatalf("summary = %d %s", a.code, a.body)
			}
			if _, in := sa.Rooms[f.room]; in != c.in {
				t.Fatalf("summary = %s, want the room: %v", a.body, c.in)
			}
		})
	}
	t.Run("summary/member-late-sees-nothing-earlier", func(t *testing.T) {
		a := do(t, f.s, who(l), "POST", "/v1/summary", SummaryRequest{Reader: agentP(l, "delta"), Rooms: []string{f.room}})
		var sa SummaryAnswer
		_ = json.Unmarshal(a.body, &sa)
		for _, at := range sa.Rooms[f.room].OtherSinceOwn {
			if at.Before(rt0.Add(4 * time.Minute)) {
				t.Fatalf("a time before the late member's since: %s", a.body)
			}
		}
	})

	// GET /v1/status: never over TCP (see TestStatusSupervisorOnly).
	for _, c := range []struct {
		name string
		by   *identity.Identity
	}{{"status/owner", o}, {"status/member", m}, {"status/past", p}, {"status/none", x}} {
		t.Run(c.name, func(t *testing.T) {
			if a := do(t, f.s, who(c.by), "GET", "/v1/status", nil); a.code != 404 {
				t.Fatalf("status = %d %s", a.code, a.body)
			}
		})
	}

	// PUT by the owner last: it changes the room.
	t.Run("put/owner", func(t *testing.T) {
		f.clock = rt0.Add(8 * time.Minute)
		r := mustParseRec(t, rev3)
		r.Rev, r.Time = 4, f.clock
		b, err := o.SignRoom(*r)
		if err != nil {
			t.Fatal(err)
		}
		if a := f.put(o, b); a.code != 200 || !bytes.Contains(a.body, []byte(`"rev":4`)) {
			t.Fatalf("put = %d %s", a.code, a.body)
		}
	})
}

func mustParseRec(t *testing.T, b []byte) *identity.Record {
	t.Helper()
	r, err := identity.ParseRecord(b)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// putRefused: by, who is not the owner, cannot write the room's record,
// even one the owner signed; the record stays as it was.
func putRefused(t *testing.T, f *rfix, by *identity.Identity) {
	t.Helper()
	before := do(t, f.s, who(f.o), "GET", "/v1/rooms/"+f.room, nil)
	r := mustParseRec(t, before.body)
	r.Rev++
	r.Time = f.clock
	b, err := f.o.SignRoom(*r)
	if err != nil {
		t.Fatal(err)
	}
	if a := f.put(by, b); a.code != 403 {
		t.Fatalf("put = %d %s", a.code, a.body)
	}
	if after := do(t, f.s, who(f.o), "GET", "/v1/rooms/"+f.room, nil); !bytes.Equal(after.body, before.body) {
		t.Fatal("the record changed")
	}
}

// TestRecordsRequiredNoRecord (B5): with records required, an id that has
// no record is not reached by any route, the owner's included: no post,
// read or mark; a summary leaves it out; the list does not name it.
func TestRecordsRequiredNoRecord(t *testing.T) {
	f := newRFix(t, nil)
	bare := ids.Room(f.o.ID(), ids.NamedSlot("bare"))
	m := f.msg(f.o, bare, agentP(f.o, "alpha"), nil, nil)
	if a := f.post(f.o, m); a.code != 404 {
		t.Fatalf("post = %d %s", a.code, a.body)
	}
	if _, a := f.history(f.o, bare); a.code != 404 {
		t.Fatalf("history = %d %s", a.code, a.body)
	}
	if a := do(t, f.s, who(f.o), "POST", "/v1/rooms/"+bare+"/marks", Mark{Kind: MarkRead, Reader: agentP(f.o, "alpha"), Upto: m.ID}); a.code != 404 {
		t.Fatalf("mark = %d %s", a.code, a.body)
	}
	a := do(t, f.s, who(f.o), "POST", "/v1/summary", SummaryRequest{Reader: agentP(f.o, "alpha"), Rooms: []string{bare}})
	if a.code != 200 || !bytes.Contains(a.body, []byte(`"rooms":{}`)) {
		t.Fatalf("summary = %d %s", a.code, a.body)
	}
	if l, a := f.list(f.o, f.o, ""); a.code != 200 || len(l.Rooms) != 0 {
		t.Fatalf("list = %d %s", a.code, a.body)
	}
	if a := do(t, f.s, who(f.o), "GET", "/v1/rooms/"+bare, nil); a.code != 404 {
		t.Fatalf("get = %d %s", a.code, a.body)
	}
	// An owner the server does not serve is not found either.
	foreign := ids.Room(other, ids.NamedSlot("x"))
	if a := f.post(f.o, f.msg(f.o, foreign, agentP(f.o, "alpha"), nil, nil)); a.code != 404 {
		t.Fatalf("post to an unserved owner = %d %s", a.code, a.body)
	}
}

// TestRecordsRequiredRemovedRoutes: the routes of the shared book answer
// 404 with records required.
func TestRecordsRequiredRemovedRoutes(t *testing.T) {
	f := newRFix(t, nil)
	if a := do(t, f.s, who(f.o), "GET", "/v1/shared", nil); a.code != 404 {
		t.Fatalf("shared = %d %s", a.code, a.body)
	}
	if a := do(t, f.s, who(f.o), "POST", "/v1/connect", ConnectRequest{Card: json.RawMessage(`{}`)}); a.code != 404 {
		t.Fatalf("connect = %d %s", a.code, a.body)
	}
}

// TestNoDeleteRoute: a room is deleted by the PUT of a tombstone only; a
// DELETE does not reach it.
func TestNoDeleteRoute(t *testing.T) {
	f := newRFix(t, nil)
	rev1, _, _ := matrix(t, f)
	_ = rev1
	if a := do(t, f.s, who(f.o), "DELETE", "/v1/rooms/"+f.room, nil); a.code == 200 {
		t.Fatalf("delete = %d %s", a.code, a.body)
	}
	if a := do(t, f.s, who(f.o), "GET", "/v1/rooms/"+f.room, nil); a.code != 200 {
		t.Fatalf("the record after a DELETE = %d", a.code)
	}
}

// TestPastMemberGetsClosingRecord (S2): a past member is served the record
// in which its span closed, never a later one, and its rows stay inside
// its span; a later change of the room does not reach it.
func TestPastMemberGetsClosingRecord(t *testing.T) {
	f := newRFix(t, nil)
	_, rev2, rev3 := matrix(t, f)
	a := do(t, f.s, who(f.p), "GET", "/v1/rooms/"+f.room, nil)
	if a.code != 200 || !bytes.Equal(a.body, rev2) || bytes.Equal(a.body, rev3) {
		t.Fatalf("past member gets %d %s", a.code, a.body)
	}
	// Restarted, the server serves the same.
	f.start(nil)
	if a := do(t, f.s, who(f.p), "GET", "/v1/rooms/"+f.room, nil); !bytes.Equal(a.body, rev2) {
		t.Fatalf("after a restart the past member gets %s", a.body)
	}
	if l, _ := f.list(f.p, f.o, ""); len(l.Rooms) != 1 || l.Rooms[0].Rev != 2 {
		t.Fatalf("after a restart the past member lists %+v", l)
	}
	// Its entry dropped from the record (the owner's list was full): no
	// longer a past member.
	f.clock = rt0.Add(10 * time.Minute)
	r := mustParseRec(t, rev3)
	r.Rev, r.Time = 4, f.clock
	r.Members = slices.DeleteFunc(r.Members, func(m identity.Member) bool { return m.Instance == f.p.ID() })
	b, err := f.o.SignRoom(*r)
	if err != nil {
		t.Fatal(err)
	}
	f.mustPut(f.o, b)
	if a := do(t, f.s, who(f.p), "GET", "/v1/rooms/"+f.room, nil); a.code != 404 {
		t.Fatalf("a dropped entry gets %d %s", a.code, a.body)
	}
}
