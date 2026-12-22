package chatserver

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
)

// rfix is a central server with records required, its clock in the test's
// hands, and five served instances: o owns the room, m is a member, p a
// past member, l a member that joined late, x is served with no entry.
type rfix struct {
	t             *testing.T
	s             *Server
	dir           string
	srv           *identity.Identity
	clock         time.Time
	o, m, p, l, x *identity.Identity
	room          string
	seq           int
	pins          []identity.Pin // the served list at start; nil: all five
}

// rt0 is the fixture's start: records and rows are dated from it.
var rt0 = time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

func newRFix(t *testing.T, quotas map[string]Quota) *rfix {
	t.Helper()
	f := &rfix{t: t, srv: newIdentity(t), clock: rt0, dir: t.TempDir()}
	f.o, f.m, f.p, f.l, f.x = newIdentity(t), newIdentity(t), newIdentity(t), newIdentity(t), newIdentity(t)
	f.room = ids.Room(f.o.ID(), ids.NamedSlot("plans"))
	f.start(quotas)
	return f
}

// start (again) runs the server on the fixture's state directory.
func (f *rfix) start(quotas map[string]Quota) {
	f.t.Helper()
	if f.s != nil {
		_ = f.s.Close()
	}
	pins := f.pins
	if pins == nil {
		pins = []identity.Pin{f.o.Pin(), f.m.Pin(), f.p.Pin(), f.l.Pin(), f.x.Pin()}
	}
	s, err := Listen(Config{StateDir: f.dir, Listen: "127.0.0.1:0", Server: f.srv, Pins: pins, Quotas: quotas, RecordsRequired: true})
	if err != nil {
		f.t.Fatal(err)
	}
	s.now = func() time.Time { return f.clock }
	f.s = s
	f.t.Cleanup(func() { _ = s.Close() })
}

func who(id *identity.Identity) *Caller { return &Caller{Instance: id.ID(), Key: id.PublicKey()} }

func agentP(id *identity.Identity, name string) string {
	return ids.Party{Kind: ids.KindAgent, Instance: id.ID(), Name: name}.String()
}

func userP(id *identity.Identity, login string) string {
	return ids.Party{Kind: ids.KindUser, Instance: id.ID(), Name: login}.String()
}

// ent is a member entry of id over [since, until) with one key span and
// the agents and people given ("@" in a name makes it a login).
func ent(id *identity.Identity, since, until time.Time, parties ...string) identity.Member {
	m := identity.Member{Instance: id.ID(), Span: identity.Span{Since: since, Until: until},
		Keys: []identity.KeySpan{{Key: id.PublicKey(), Span: identity.Span{Since: since, Until: until}}}}
	for _, p := range parties {
		ps := identity.PartySpan{Name: p, Span: identity.Span{Since: since, Until: until}}
		if strings.Contains(p, "@") {
			m.People = append(m.People, ps)
		} else {
			m.Agents = append(m.Agents, ps)
		}
	}
	slices.SortFunc(m.Agents, func(a, b identity.PartySpan) int { return strings.Compare(a.Name, b.Name) })
	slices.SortFunc(m.People, func(a, b identity.PartySpan) int { return strings.Compare(a.Name, b.Name) })
	return m
}

// sign signs a record of room by owner, its entries sorted.
func sign(t *testing.T, owner *identity.Identity, room string, rev uint64, at, cut time.Time, ms ...identity.Member) []byte {
	t.Helper()
	ms = slices.Clone(ms)
	slices.SortFunc(ms, func(a, b identity.Member) int { return strings.Compare(a.Instance, b.Instance) })
	b, err := owner.SignRoom(identity.Record{ID: room, Rev: rev, Time: at, Cut: cut, Members: ms})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func tombstone(t *testing.T, owner *identity.Identity, room string, rev uint64, at time.Time) []byte {
	t.Helper()
	b, err := owner.SignRoom(identity.NewTombstone(room, rev, at, owner.PublicKey()))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (f *rfix) put(by *identity.Identity, b []byte) answer {
	f.t.Helper()
	rec, err := identity.ParseRecord(b)
	if err != nil {
		f.t.Fatal(err)
	}
	return do(f.t, f.s, who(by), "PUT", "/v1/rooms/"+rec.ID, b)
}

func (f *rfix) mustPut(by *identity.Identity, b []byte) {
	f.t.Helper()
	if a := f.put(by, b); a.code != 200 {
		f.t.Fatalf("PUT = %d %s", a.code, a.body)
	}
}

// msg is a message of by's party from in room, signed by by, at the clock.
func (f *rfix) msg(by *identity.Identity, room, from string, to []string, states map[string]string) msgstore.Message {
	f.seq++
	m := msgstore.Message{ID: msgID(by.ID(), f.seq), Room: room, From: from, To: to, Kind: msgstore.KindMsg,
		Text: fmt.Sprintf("message %d", f.seq), Time: f.clock, States: states}
	if p, _ := ids.ParseParty(from); p.Kind == ids.KindSystem {
		m.Kind = msgstore.KindSystem
	}
	m.Sig = by.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind,
		Tier: m.Tier, Time: m.Time, Text: m.Text})
	return m
}

func (f *rfix) post(by *identity.Identity, m msgstore.Message) answer {
	f.t.Helper()
	return do(f.t, f.s, who(by), "POST", postPath(m.Room), m)
}

func (f *rfix) mustPost(by *identity.Identity, m msgstore.Message) {
	f.t.Helper()
	if a := f.post(by, m); a.code != 200 {
		f.t.Fatalf("post = %d %s", a.code, a.body)
	}
}

// history is the texts of a page of room as by reads it, or the answer.
func (f *rfix) history(by *identity.Identity, room string) ([]string, answer) {
	f.t.Helper()
	a := do(f.t, f.s, who(by), "GET", postPath(room), nil)
	if a.code != 200 {
		return nil, a
	}
	var p Page
	if err := json.Unmarshal(a.body, &p); err != nil {
		f.t.Fatal(err)
	}
	out := []string{}
	for _, m := range p.Messages {
		out = append(out, m.Text)
	}
	return out, a
}

func (f *rfix) list(by, owner *identity.Identity, after string) (RoomList, answer) {
	f.t.Helper()
	q := "/v1/rooms?owner=" + owner.ID()
	if after != "" {
		q += "&after=" + after
	}
	a := do(f.t, f.s, who(by), "GET", q, nil)
	var l RoomList
	if a.code == 200 {
		if err := json.Unmarshal(a.body, &l); err != nil {
			f.t.Fatal(err)
		}
	}
	return l, a
}

func digest(t *testing.T, b []byte) string {
	t.Helper()
	r, err := identity.ParseRecord(b)
	if err != nil {
		t.Fatal(err)
	}
	return r.DigestHex()
}
