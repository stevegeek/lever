package identity

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/ids"
)

// The instances of the record tests. testUUID (card_test.go) owns the room.
const (
	peerUUID  = "1b2c3d4e-5f60-4718-8293-a4b5c6d7e8f9"
	thirdUUID = "2c3d4e5f-6071-4829-9a4b-5c6d7e8f9012"
)

var t0 = time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

func at(d time.Duration) time.Time { return t0.Add(d) }

// fx holds deterministic identities: Ed25519 signing is deterministic, so
// every signature in these tests is fixed.
type fx struct {
	owner, peer, third, old *Identity
	id                      string
}

func newFx(t testing.TB) fx {
	return fx{
		owner: fixedIdentity(t, 1, testUUID),
		peer:  fixedIdentity(t, 2, peerUUID),
		third: fixedIdentity(t, 3, thirdUUID),
		old:   fixedIdentity(t, 9, peerUUID), // a retired key of peer
		id:    ids.Room(testUUID, ids.NamedSlot("review")),
	}
}

// base is a shared room: the owner with two agents (one removed) and a
// person, and the peer with one agent.
func (f fx) base() Record {
	return Record{
		ID: f.id, Rev: 7, Time: at(time.Hour), Cut: t0, Name: "review",
		Members: []Member{
			{
				Instance: peerUUID, Span: Span{Since: at(time.Minute)},
				Keys:   []KeySpan{{Key: f.peer.PublicKey(), Span: Span{Since: at(time.Minute)}}},
				Agents: []PartySpan{{Name: "reviewer", Span: Span{Since: at(time.Minute)}}},
			},
			{
				Instance: testUUID, Span: Span{Since: t0},
				Keys: []KeySpan{{Key: f.owner.PublicKey(), Span: Span{Since: t0}}},
				Agents: []PartySpan{
					{Name: "ci-fixer", Span: Span{Since: t0, Until: at(30 * time.Minute)}},
					{Name: "scheduler", Span: Span{Since: t0}},
				},
				People: []PartySpan{{Name: "op@example.com", Span: Span{Since: t0}}},
			},
		},
	}
}

func (f fx) ownerTrust() Trust {
	return Trust{Self: testUUID, SelfKey: f.owner.PublicKey(), Pins: map[string]ed25519.PublicKey{peerUUID: f.peer.PublicKey()}}
}

func (f fx) peerTrust() Trust {
	return Trust{Self: peerUUID, SelfKey: f.peer.PublicKey(), Pins: map[string]ed25519.PublicKey{testUUID: f.owner.PublicKey()}}
}

func (f fx) serverTrust() Trust {
	return Trust{Pins: map[string]ed25519.PublicKey{
		testUUID: f.owner.PublicKey(), peerUUID: f.peer.PublicKey(), thirdUUID: f.third.PublicKey(),
	}}
}

func now() VerifyCheck { return VerifyCheck{Now: at(time.Hour), Reader: true} }

// sign signs r with the owner through SignRoom, which must accept it.
func (f fx) sign(t testing.TB, r Record) []byte {
	t.Helper()
	b, err := f.owner.SignRoom(r)
	if err != nil {
		t.Fatalf("SignRoom: %v", err)
	}
	return b
}

// forge signs r with i's key and no check at all: what a hostile owner, a
// hostile server or a bug could send.
func forge(i *Identity, r Record) []byte {
	r.V = RecordVersion
	r.Sig = ed25519.Sign(i.priv, r.SigningBytes())
	return r.Marshal()
}

func mustParse(t testing.TB, b []byte) *Record {
	t.Helper()
	r, err := ParseRecord(b)
	if err != nil {
		t.Fatalf("ParseRecord: %v", err)
	}
	return r
}

// replace1 replaces the one occurrence of old in b.
func replace1(t testing.TB, b []byte, old, new string) []byte {
	t.Helper()
	if n := bytes.Count(b, []byte(old)); n != 1 {
		t.Fatalf("%q occurs %d times in %s", old, n, b)
	}
	return bytes.Replace(b, []byte(old), []byte(new), 1)
}

// nonCanonical flips a padding bit of standard base64, which a lenient
// decoder reads as the same bytes.
func nonCanonical(s string) string {
	const alpha = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	i := len(strings.TrimRight(s, "=")) - 1
	v := strings.IndexByte(alpha, s[i])
	return s[:i] + string(alpha[v^1]) + s[i+1:]
}

var lowOrder = ed25519.PublicKey(append([]byte{1}, make([]byte, 31)...))

func TestRoomRecordGolden(t *testing.T) {
	f := newFx(t)
	b := f.sign(t, f.base())
	golden(t, "roomrec.json.golden", b)
	r := mustParse(t, b)
	golden(t, "roomrec-signed.golden", r.SigningBytes())
	tomb := f.sign(t, NewTombstone(f.id, 9, at(2*time.Hour), f.owner.PublicKey()))
	golden(t, "roomrec-tombstone.json.golden", tomb)

	// The head of the signed bytes, spelled out: domain, v, id, rev, time,
	// cut, deleted, name hash, member count.
	head := "lever-roomrec-v1\n1\n" + f.id + "\n7\n2026-12-21T11:00:00.000000000Z\n2026-12-21T10:00:00.000000000Z\n0\n" +
		textHash("review") + "\n2\nm\n" + peerUUID + "\n2026-12-21T10:01:00.000000000Z\n-\n1\n1\n0\nk\n" +
		base64.StdEncoding.EncodeToString(f.peer.PublicKey()) + "\n2026-12-21T10:01:00.000000000Z\n-\na\nreviewer\n"
	if !strings.HasPrefix(string(r.SigningBytes()), head) {
		t.Fatalf("signed bytes:\n%s\nwant prefix:\n%s", r.SigningBytes(), head)
	}
	if !strings.HasSuffix(string(r.SigningBytes()), "p\nop@example.com\n2026-12-21T10:00:00.000000000Z\n-\n") {
		t.Fatalf("signed bytes end: %q", r.SigningBytes())
	}
	if !bytes.Equal(r.Marshal(), b) {
		t.Fatal("Marshal(ParseRecord(b)) != b")
	}
}

// TestSignedBytesCover: v, cut, deleted and the name are signed, so a
// change to any of them breaks the signature (rule 4).
func TestSignedBytesCover(t *testing.T) {
	f := newFx(t)
	r := mustParse(t, f.sign(t, f.base()))
	for name, change := range map[string]func(*Record){
		"v":       func(r *Record) { r.V = 2 },
		"cut":     func(r *Record) { r.Cut = r.Cut.Add(time.Nanosecond) },
		"deleted": func(r *Record) { r.Deleted = true },
		"name":    func(r *Record) { r.Name = "reviews" },
		"until":   func(r *Record) { r.Members[1].Agents[0].Until = r.Members[1].Agents[0].Until.Add(-time.Second) },
		"open":    func(r *Record) { r.Members[1].Agents[0].Until = time.Time{} },
	} {
		c := *r
		c.Members = cloneMembers(r.Members)
		change(&c)
		if bytes.Equal(c.SigningBytes(), r.SigningBytes()) {
			t.Errorf("%s: the signed bytes do not change", name)
		}
		if ed25519.Verify(f.owner.PublicKey(), c.SigningBytes(), r.Sig) {
			t.Errorf("%s: the signature still verifies", name)
		}
	}
}

func cloneMembers(ms []Member) []Member {
	out := make([]Member, len(ms))
	for i, m := range ms {
		m.Keys = append([]KeySpan(nil), m.Keys...)
		m.Agents = append([]PartySpan(nil), m.Agents...)
		m.People = append([]PartySpan(nil), m.People...)
		out[i] = m
	}
	return out
}

func TestRoomRecordVerifies(t *testing.T) {
	f := newFx(t)
	b := f.sign(t, f.base())
	for name, tr := range map[string]Trust{"owner": f.ownerTrust(), "peer": f.peerTrust(), "server": f.serverTrust()} {
		r, err := VerifyRoom(b, tr, now())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if r.Owner() != testUUID || r.Rev != 7 || len(r.Members) != 2 {
			t.Fatalf("%s: %+v", name, r)
		}
	}
	// The tombstone verifies (B2.1).
	tomb := f.sign(t, NewTombstone(f.id, 9, at(time.Hour), f.owner.PublicKey()))
	for name, tr := range map[string]Trust{"owner": f.ownerTrust(), "peer": f.peerTrust(), "server": f.serverTrust()} {
		if _, err := VerifyRoom(tomb, tr, now()); err != nil {
			t.Fatalf("tombstone, %s: %v", name, err)
		}
	}
}

type ruleCase struct {
	name  string
	b     func(t *testing.T, f fx) []byte
	trust func(f fx) Trust // default peerTrust
	check func() VerifyCheck
	rule  int // 0: accepted
}

// withRecord builds the case's bytes from the base record changed by fn,
// signed with no check by the owner's key.
func withRecord(fn func(f fx, r *Record)) func(t *testing.T, f fx) []byte {
	return func(t *testing.T, f fx) []byte {
		r := f.base()
		fn(f, &r)
		return forge(f.owner, r)
	}
}

// withBytes changes the signed base record's JSON.
func withBytes(old, new string) func(t *testing.T, f fx) []byte {
	return func(t *testing.T, f fx) []byte { return replace1(t, f.sign(t, f.base()), old, new) }
}

func manyMembers(n, open int, f fx) []Member {
	ms := []Member{}
	for i := 0; len(ms) < n-1; i++ {
		inst := fmt.Sprintf("%08x-0000-4000-8000-%012x", i, i)
		m := Member{Instance: inst, Span: Span{Since: t0}}
		if len(ms) >= open-1 {
			m.Until = at(time.Minute)
		}
		ms = append(ms, m)
	}
	owner := f.base().Members[1]
	ms = append(ms, owner)
	sortMembers(ms)
	return ms
}

func sortMembers(ms []Member) {
	for i := range ms {
		for j := i + 1; j < len(ms); j++ {
			if ms[j].Instance < ms[i].Instance {
				ms[i], ms[j] = ms[j], ms[i]
			}
		}
	}
}

func parties(n, open int, prefix string) []PartySpan {
	var out []PartySpan
	for i := 0; i < n; i++ {
		s := PartySpan{Name: fmt.Sprintf("%s%03d", prefix, i), Span: Span{Since: t0}}
		if i >= open {
			s.Until = at(time.Minute)
		}
		out = append(out, s)
	}
	return out
}

func keySpans(n int, last ed25519.PublicKey) []KeySpan {
	var out []KeySpan
	for i := 0; i < n-1; i++ {
		k := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{byte(100 + i)}, ed25519.SeedSize)).Public().(ed25519.PublicKey)
		out = append(out, KeySpan{Key: k, Span: Span{Since: at(time.Duration(i) * time.Minute), Until: at(time.Duration(i+1) * time.Minute)}})
	}
	return append(out, KeySpan{Key: last, Span: Span{Since: at(time.Duration(n-1) * time.Minute)}})
}

func TestVerifyRules(t *testing.T) {
	tomb := func(fn func(f fx, r *Record)) func(t *testing.T, f fx) []byte {
		return func(t *testing.T, f fx) []byte {
			r := NewTombstone(f.id, 9, at(time.Hour), f.owner.PublicKey())
			fn(f, &r)
			return forge(f.owner, r)
		}
	}
	cases := []ruleCase{
		// Rule 1: size, counts, characters, encodings.
		{name: "over 16 KiB", b: func(t *testing.T, f fx) []byte {
			return append(f.sign(t, f.base()), bytes.Repeat([]byte(" "), MaxRecordBytes)...)
		}, rule: 1},
		{name: "invalid UTF-8", b: withBytes(`"name":"review"`, "\"name\":\"revi\xffw\""), rule: 1},
		{name: "unknown field", b: withBytes(`"v":1,`, `"v":1,"x":1,`), rule: 1},
		{name: "data after", b: func(t *testing.T, f fx) []byte { return append(f.sign(t, f.base()), "{}"...) }, rule: 1},
		{name: "not an object", b: func(*testing.T, fx) []byte { return []byte(`[]`) }, rule: 1},
		{name: "version 2", b: withBytes(`"v":1,`, `"v":2,`), rule: 1},
		{name: "version as float", b: withBytes(`"v":1,`, `"v":1.0,`), rule: 1},
		{name: "rev 0", b: withBytes(`"rev":7,`, `"rev":0,`), rule: 1},
		{name: "rev negative", b: withBytes(`"rev":7,`, `"rev":-1,`), rule: 1},
		{name: "rev 2^62+1", b: withBytes(`"rev":7,`, `"rev":`+strconv.FormatUint(MaxRev+1, 10)+`,`), rule: 1},
		{name: "rev 2^64", b: withBytes(`"rev":7,`, `"rev":18446744073709551616,`), rule: 1},
		{name: "rev as string", b: withBytes(`"rev":7,`, `"rev":"7",`), rule: 1},
		{name: "time without fraction", b: withBytes(`"time":"2026-12-21T11:00:00.000000000Z"`, `"time":"2026-12-21T11:00:00Z"`), rule: 1},
		{name: "time with offset", b: withBytes(`"time":"2026-12-21T11:00:00.000000000Z"`, `"time":"2026-12-21T11:00:00.000000000+00:00"`), rule: 1},
		{name: "time in another zone", b: withBytes(`"time":"2026-12-21T11:00:00.000000000Z"`, `"time":"2026-12-21T12:00:00.000000000+01:00"`), rule: 1},
		{name: "cut empty", b: withBytes(`"cut":"2026-12-21T10:00:00.000000000Z"`, `"cut":""`), rule: 1},
		{name: "since empty", b: withBytes(`"name":"reviewer","since":"2026-12-21T10:01:00.000000000Z"`, `"name":"reviewer","since":""`), rule: 1},
		{name: "until dash", b: withBytes(`"name":"reviewer","since":"2026-12-21T10:01:00.000000000Z","until":""`, `"name":"reviewer","since":"2026-12-21T10:01:00.000000000Z","until":"-"`), rule: 1},
		{name: "zero time", b: withBytes(`"cut":"2026-12-21T10:00:00.000000000Z"`, `"cut":"0001-01-01T00:00:00.000000000Z"`), rule: 1},
		{name: "key not canonical base64", b: func(t *testing.T, f fx) []byte {
			k := base64.StdEncoding.EncodeToString(f.peer.PublicKey())
			return replace1(t, f.sign(t, f.base()), k, nonCanonical(k))
		}, rule: 1},
		{name: "key without padding", b: func(t *testing.T, f fx) []byte {
			k := base64.StdEncoding.EncodeToString(f.peer.PublicKey())
			return replace1(t, f.sign(t, f.base()), k, strings.TrimRight(k, "="))
		}, rule: 1},
		{name: "key with a newline", b: func(t *testing.T, f fx) []byte {
			k := base64.StdEncoding.EncodeToString(f.peer.PublicKey())
			return replace1(t, f.sign(t, f.base()), k, k[:10]+`\n`+k[10:])
		}, rule: 1},
		{name: "key 31 bytes", b: withRecord(func(f fx, r *Record) { r.Members[0].Keys[0].Key = r.Members[0].Keys[0].Key[:31] }), rule: 1},
		{name: "sig not canonical base64", b: func(t *testing.T, f fx) []byte {
			b := f.sign(t, f.base())
			s := base64.StdEncoding.EncodeToString(mustParse(t, b).Sig)
			return replace1(t, b, s, nonCanonical(s))
		}, rule: 1},
		{name: "sig empty", b: func(t *testing.T, f fx) []byte {
			b := f.sign(t, f.base())
			return replace1(t, b, base64.StdEncoding.EncodeToString(mustParse(t, b).Sig), "")
		}, rule: 1},
		{name: "low-order key", b: withRecord(func(f fx, r *Record) { r.Members[0].Keys[0].Key = lowOrder }), rule: 1},
		{name: "name upper case", b: withRecord(func(f fx, r *Record) { r.Name = "Review" }), rule: 1},
		{name: "name 65 bytes", b: withRecord(func(f fx, r *Record) { r.Name = strings.Repeat("a", 65) }), rule: 1},
		{name: "name 64 bytes", b: func(t *testing.T, f fx) []byte {
			r := f.base()
			r.Name = strings.Repeat("a", 64)
			return f.sign(t, r)
		}},
		{name: "name with newline", b: withRecord(func(f fx, r *Record) { r.Name = "a\nb" }), rule: 1},
		{name: "name with space", b: withRecord(func(f fx, r *Record) { r.Name = "a b" }), rule: 1},
		{name: "instance upper case", b: withRecord(func(f fx, r *Record) { r.Members[0].Instance = strings.ToUpper(peerUUID) }), rule: 1},
		{name: "instance not version 4", b: withRecord(func(f fx, r *Record) {
			r.Members[0].Instance = "1b2c3d4e-5f60-1718-8293-a4b5c6d7e8f9"
		}), rule: 1},
		{name: "agent not a slug", b: withRecord(func(f fx, r *Record) { r.Members[0].Agents[0].Name = "Reviewer" }), rule: 1},
		{name: "agent with slash", b: withRecord(func(f fx, r *Record) { r.Members[0].Agents[0].Name = "a/b" }), rule: 1},
		{name: "login upper case", b: withRecord(func(f fx, r *Record) { r.Members[1].People[0].Name = "Op@example.com" }), rule: 1},
		{name: "login with newline", b: withRecord(func(f fx, r *Record) { r.Members[1].People[0].Name = "op@example.com\nk" }), rule: 1},
		{name: "login with zero-width space", b: withRecord(func(f fx, r *Record) { r.Members[1].People[0].Name = "op\u200b@example.com" }), rule: 1},
		{name: "login with line separator", b: withRecord(func(f fx, r *Record) { r.Members[1].People[0].Name = "op\u2028@example.com" }), rule: 1},
		{name: "login with slash", b: withRecord(func(f fx, r *Record) { r.Members[1].People[0].Name = "op/x@example.com" }), rule: 1},
		{name: "login 255 bytes", b: withRecord(func(f fx, r *Record) { r.Members[1].People[0].Name = strings.Repeat("a", 255) }), rule: 1},
		{name: "login empty", b: withRecord(func(f fx, r *Record) { r.Members[1].People[0].Name = "" }), rule: 1},
		{name: "17 entries", b: withRecord(func(f fx, r *Record) { r.Members = manyMembers(17, 1, f) }), rule: 1},
		{name: "9 open entries", b: withRecord(func(f fx, r *Record) { r.Members = manyMembers(9, 9, f) }), rule: 1},
		{name: "5 key spans", b: withRecord(func(f fx, r *Record) { r.Members[1].Keys = keySpans(5, f.owner.PublicKey()) }), rule: 1},
		{name: "129 party spans", b: withRecord(func(f fx, r *Record) { r.Members[1].Agents = parties(129, 10, "a") }), rule: 1},
		{name: "65 open party spans", b: withRecord(func(f fx, r *Record) { r.Members[1].Agents = parties(65, 65, "a") }), rule: 1},

		// Rule 2: canonical order and shape.
		{name: "whitespace", b: withBytes(`{"v":1,`, `{ "v":1,`), rule: 2},
		{name: "trailing newline", b: func(t *testing.T, f fx) []byte { return append(f.sign(t, f.base()), '\n') }, rule: 2},
		{name: "field order", b: withBytes(`"name":"review","deleted":false`, `"deleted":false,"name":"review"`), rule: 2},
		{name: "field case", b: withBytes(`"name":"review"`, `"Name":"review"`), rule: 2},
		{name: "field twice", b: withBytes(`"name":"review"`, `"name":"x","name":"review"`), rule: 2},
		{name: "field missing", b: withBytes(`"deleted":false,`, ``), rule: 2},
		{name: "null list", b: withBytes(`"people":[]`, `"people":null`), rule: 2},
		{name: "escaped character", b: withBytes(`"op@example.com"`, `"op@ex\u0061mple.com"`), rule: 2},
		{name: "escaped slash", b: withBytes(`"op@example.com"`, `"op@example\/com"`), rule: 1}, // decodes to a slash: not a login
		{name: "entries out of order", b: withRecord(func(f fx, r *Record) { r.Members[0], r.Members[1] = r.Members[1], r.Members[0] }), rule: 2},
		{name: "instance twice", b: withRecord(func(f fx, r *Record) {
			m := r.Members[1]
			m.Agents, m.People = nil, nil
			r.Members = append(r.Members, m)
		}), rule: 2},
		{name: "entry since equals until", b: withRecord(func(f fx, r *Record) {
			r.Members[0].Until = r.Members[0].Since
			r.Members[0].Keys[0].Until = r.Members[0].Since
			r.Members[0].Agents[0].Until = r.Members[0].Since
		}), rule: 2},
		{name: "key since after until", b: withRecord(func(f fx, r *Record) {
			r.Members[1].Keys = []KeySpan{{Key: f.third.PublicKey(), Span: Span{Since: at(2 * time.Minute), Until: at(time.Minute)}}, r.Members[1].Keys[0]}
		}), rule: 2},
		{name: "key spans overlap", b: withRecord(func(f fx, r *Record) {
			r.Members[1].Keys = []KeySpan{
				{Key: f.third.PublicKey(), Span: Span{Since: t0, Until: at(20 * time.Minute)}},
				{Key: f.owner.PublicKey(), Span: Span{Since: at(10 * time.Minute)}},
			}
		}), rule: 2},
		{name: "two open keys", b: withRecord(func(f fx, r *Record) {
			r.Members[1].Keys = []KeySpan{{Key: f.third.PublicKey(), Span: Span{Since: t0}}, {Key: f.owner.PublicKey(), Span: Span{Since: at(time.Minute)}}}
		}), rule: 2},
		{name: "keys out of order", b: withRecord(func(f fx, r *Record) {
			r.Members[1].Keys = []KeySpan{
				{Key: f.owner.PublicKey(), Span: Span{Since: at(10 * time.Minute)}},
				{Key: f.third.PublicKey(), Span: Span{Since: t0, Until: at(10 * time.Minute)}},
			}
		}), rule: 2},
		{name: "key before its entry", b: withRecord(func(f fx, r *Record) { r.Members[0].Keys[0].Since = t0 }), rule: 2},
		{name: "open key in a closed entry", b: withRecord(func(f fx, r *Record) {
			r.Members[0].Until = at(30 * time.Minute)
			r.Members[0].Agents[0].Until = at(30 * time.Minute)
		}), rule: 2},
		{name: "key ends after its entry", b: withRecord(func(f fx, r *Record) {
			r.Members[0].Until = at(30 * time.Minute)
			r.Members[0].Agents[0].Until = at(30 * time.Minute)
			r.Members[0].Keys[0].Until = at(31 * time.Minute)
		}), rule: 2},
		{name: "agent after its entry", b: withRecord(func(f fx, r *Record) {
			r.Members[0].Until = at(30 * time.Minute)
			r.Members[0].Keys[0].Until = at(30 * time.Minute)
		}), rule: 2},
		{name: "span before cut", b: withRecord(func(f fx, r *Record) { r.Cut = at(5 * time.Minute) }), rule: 2},
		{name: "cut after time", b: withRecord(func(f fx, r *Record) {
			r.Cut = at(2 * time.Hour)
			for i := range r.Members {
				r.Members[i] = shift(r.Members[i], 2*time.Hour)
			}
		}), rule: 2},
		{name: "agents out of order", b: withRecord(func(f fx, r *Record) {
			a := r.Members[1].Agents
			a[0], a[1] = a[1], a[0]
		}), rule: 2},
		{name: "one agent's spans overlap", b: withRecord(func(f fx, r *Record) {
			r.Members[1].Agents = []PartySpan{
				{Name: "scheduler", Span: Span{Since: t0, Until: at(20 * time.Minute)}},
				{Name: "scheduler", Span: Span{Since: at(10 * time.Minute)}},
			}
		}), rule: 2},
		{name: "one agent open twice", b: withRecord(func(f fx, r *Record) {
			r.Members[1].Agents = []PartySpan{{Name: "scheduler", Span: Span{Since: t0}}, {Name: "scheduler", Span: Span{Since: at(time.Minute)}}}
		}), rule: 2},
		{name: "one person's spans out of order", b: withRecord(func(f fx, r *Record) {
			r.Members[1].People = []PartySpan{
				{Name: "op@example.com", Span: Span{Since: at(20 * time.Minute)}},
				{Name: "op@example.com", Span: Span{Since: t0, Until: at(10 * time.Minute)}},
			}
		}), rule: 2},
		{name: "a party again after its span", b: withRecord(func(f fx, r *Record) {
			r.Members[1].People = []PartySpan{
				{Name: "op@example.com", Span: Span{Since: t0, Until: at(10 * time.Minute)}},
				{Name: "op@example.com", Span: Span{Since: at(10 * time.Minute)}},
			}
		})},

		// Rule 2: the tombstone shape (B2.1).
		{name: "tombstone", b: tomb(func(fx, *Record) {})},
		{name: "tombstone with a name", b: tomb(func(f fx, r *Record) { r.Name = "review" }), rule: 2},
		{name: "tombstone with an agent", b: tomb(func(f fx, r *Record) {
			r.Members[0].Agents = []PartySpan{{Name: "scheduler", Span: Span{Since: r.Time}}}
		}), rule: 2},
		{name: "tombstone with a person", b: tomb(func(f fx, r *Record) {
			r.Members[0].People = []PartySpan{{Name: "op@example.com", Span: Span{Since: r.Time, Until: r.Time.Add(time.Second)}}}
		}), rule: 2},
		{name: "tombstone with another entry", b: tomb(func(f fx, r *Record) {
			r.Members = append([]Member{{Instance: peerUUID, Span: Span{Since: r.Time, Until: r.Time.Add(time.Second)}}}, r.Members...)
		}), rule: 2},
		{name: "tombstone with a closed key", b: tomb(func(f fx, r *Record) {
			r.Members[0].Keys[0].Since = r.Time.Add(time.Second)
			r.Members[0].Keys = append([]KeySpan{{Key: f.third.PublicKey(), Span: Span{Since: r.Time, Until: r.Time.Add(time.Second)}}}, r.Members[0].Keys...)
		}), rule: 2},
		{name: "tombstone with no open key", b: tomb(func(f fx, r *Record) { r.Members[0].Keys[0].Until = r.Time.Add(time.Second) }), rule: 2},
		{name: "tombstone with a closed entry", b: tomb(func(f fx, r *Record) {
			r.Members[0].Until = r.Time.Add(time.Second)
			r.Members[0].Keys[0].Until = r.Time.Add(time.Second)
		}), rule: 2},
		{name: "tombstone with cut before time", b: tomb(func(f fx, r *Record) { r.Cut = r.Time.Add(-time.Second) }), rule: 2},
		{name: "tombstone with no entry", b: tomb(func(f fx, r *Record) { r.Members = nil }), rule: 2},
		{name: "the base record deleted", b: withRecord(func(f fx, r *Record) { r.Deleted = true }), rule: 2},

		// Rule 3: id and owner entry.
		{name: "message id", b: withRecord(func(f fx, r *Record) { r.ID = testUUID + ".91b2c3d4e5f60718293a4b5c6d7e8f90" }), rule: 3},
		{name: "id with newline", b: withRecord(func(f fx, r *Record) { r.ID = f.id + "\n" }), rule: 3},
		{name: "owner has no entry", b: withRecord(func(f fx, r *Record) { r.ID = ids.Room(thirdUUID, "named/review") }), rule: 3},
		{name: "owner entry closed", b: withRecord(func(f fx, r *Record) {
			m := &r.Members[1]
			m.Until = at(50 * time.Minute)
			m.Keys[0].Until = m.Until
			m.Agents[1].Until = m.Until
			m.People[0].Until = m.Until
		}), rule: 3},
		{name: "owner has no open key", b: withRecord(func(f fx, r *Record) { r.Members[1].Keys[0].Until = at(50 * time.Minute) }), rule: 3},

		// Rule 4: the signature, with the owner's key as the verifier
		// knows it.
		{name: "signed by another key", b: func(t *testing.T, f fx) []byte {
			r := f.base()
			r.Members[1].Keys[0].Key = f.third.PublicKey()
			return forge(f.third, r)
		}, rule: 4},
		{name: "owner not pinned", b: func(t *testing.T, f fx) []byte { return f.sign(t, f.base()) },
			trust: func(f fx) Trust { tr := f.peerTrust(); tr.Pins = nil; return tr }, rule: 4},
		{name: "owner pinned with another key", b: func(t *testing.T, f fx) []byte { return f.sign(t, f.base()) },
			trust: func(f fx) Trust {
				tr := f.peerTrust()
				tr.Pins = map[string]ed25519.PublicKey{testUUID: f.third.PublicKey()}
				return tr
			}, rule: 4},
		{name: "owner pinned with a low-order key", b: func(t *testing.T, f fx) []byte { return f.sign(t, f.base()) },
			trust: func(f fx) Trust {
				tr := f.peerTrust()
				tr.Pins = map[string]ed25519.PublicKey{testUUID: lowOrder}
				return tr
			}, rule: 4},
		{name: "rev changed after signing", b: withBytes(`"rev":7,`, `"rev":8,`), rule: 4},
		{name: "owner verifies with its key in memory", b: func(t *testing.T, f fx) []byte { return f.sign(t, f.base()) },
			trust: func(f fx) Trust {
				tr := f.ownerTrust()
				tr.SelfKey = f.third.PublicKey()
				tr.Pins = map[string]ed25519.PublicKey{testUUID: f.owner.PublicKey()} // a pin of itself counts for nothing
				return tr
			}, rule: 4},

		// Rule 5: the owner's open key is the key that verified.
		{name: "owner lists another open key", b: withRecord(func(f fx, r *Record) {
			r.Members[1].Keys[0].Key = f.third.PublicKey()
		}), rule: 5},

		// Rule 6: open keys of pinned entries, own keys.
		{name: "pinned entry with another open key (server)", b: withRecord(func(f fx, r *Record) {
			r.Members[0].Keys[0].Key = f.third.PublicKey()
		}), trust: fx.serverTrust, rule: 6},
		{name: "pinned entry with another open key (owner)", b: withRecord(func(f fx, r *Record) {
			r.Members[0].Keys[0].Key = f.third.PublicKey()
		}), trust: fx.ownerTrust, rule: 6},
		{name: "own entry with another open key", b: withRecord(func(f fx, r *Record) {
			r.Members[0].Keys[0].Key = f.third.PublicKey()
		}), rule: 6},
		{name: "own closed key never held", b: withRecord(func(f fx, r *Record) { r.Members[0].Keys = ownKeys(f) }), rule: 6},
		{name: "own closed key retired", b: withRecord(func(f fx, r *Record) { r.Members[0].Keys = ownKeys(f) }),
			trust: func(f fx) Trust { tr := f.peerTrust(); tr.Retired = retired(f, false); return tr }},
		{name: "own closed key forgotten", b: withRecord(func(f fx, r *Record) { r.Members[0].Keys = ownKeys(f) }),
			trust: func(f fx) Trust { tr := f.peerTrust(); tr.Retired = retired(f, true); return tr }},
		{name: "own closed key forgotten, but the server", b: withRecord(func(f fx, r *Record) { r.Members[0].Keys = ownKeys(f) }),
			trust: fx.serverTrust},
		{name: "own entry closed with the current key", b: withRecord(func(f fx, r *Record) {
			r.Members[0].Until = at(30 * time.Minute)
			r.Members[0].Keys[0].Until = at(30 * time.Minute)
			r.Members[0].Agents[0].Until = at(30 * time.Minute)
		})},
		{name: "unpinned entry with any key", b: withRecord(func(f fx, r *Record) {
			r.Members = append(r.Members, Member{
				Instance: thirdUUID, Span: Span{Since: t0},
				Keys: []KeySpan{{Key: f.old.PublicKey(), Span: Span{Since: t0}}},
			})
			sortMembers(r.Members)
		})},

		// Rule 7: time ahead.
		{name: "time 11 minutes ahead", b: func(t *testing.T, f fx) []byte {
			r := f.base()
			r.Time = at(time.Hour + 11*time.Minute)
			return f.sign(t, r)
		}, rule: 7},
		{name: "time 10 minutes ahead", b: func(t *testing.T, f fx) []byte {
			r := f.base()
			r.Time = at(time.Hour + 10*time.Minute)
			return f.sign(t, r)
		}},
		{name: "no clock", b: func(t *testing.T, f fx) []byte { return f.sign(t, f.base()) },
			check: func() VerifyCheck { return VerifyCheck{} }, rule: 7},

		// Rule 9: freshness at a reader, for another owner's record.
		{name: "older than 72 hours", b: func(t *testing.T, f fx) []byte { return f.sign(t, f.base()) },
			check: func() VerifyCheck { return VerifyCheck{Now: at(74 * time.Hour), Reader: true} }, rule: 9},
		{name: "72 hours old", b: func(t *testing.T, f fx) []byte { return f.sign(t, f.base()) },
			check: func() VerifyCheck { return VerifyCheck{Now: at(73 * time.Hour), Reader: true} }},
		{name: "old, at the server", b: func(t *testing.T, f fx) []byte { return f.sign(t, f.base()) },
			trust: fx.serverTrust, check: func() VerifyCheck { return VerifyCheck{Now: at(200 * time.Hour)} }},
		{name: "old, own record", b: func(t *testing.T, f fx) []byte { return f.sign(t, f.base()) },
			trust: fx.ownerTrust, check: func() VerifyCheck { return VerifyCheck{Now: at(200 * time.Hour), Reader: true} }},
	}
	f := newFx(t)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b := c.b(t, f)
			tr := f.peerTrust()
			if c.trust != nil {
				tr = c.trust(f)
			}
			chk := now()
			if c.check != nil {
				chk = c.check()
			}
			_, err := VerifyRoom(b, tr, chk)
			if got := RecordRule(err); got != c.rule {
				t.Fatalf("rule %d (%v), want %d", got, err, c.rule)
			}
			if err != nil && !errors.Is(err, ErrRecord) {
				t.Fatalf("%v does not wrap ErrRecord", err)
			}
		})
	}
}

// ownKeys is peer's key history in a record: the old key closed, the
// current key open.
func ownKeys(f fx) []KeySpan {
	return []KeySpan{
		{Key: f.old.PublicKey(), Span: Span{Since: at(time.Minute), Until: at(2 * time.Minute)}},
		{Key: f.peer.PublicKey(), Span: Span{Since: at(2 * time.Minute)}},
	}
}

func retired(f fx, forgotten bool) RetiredKeys {
	r, err := RetiredKeys{}.Add(f.old.PublicKey(), t0, at(2*time.Minute), forgotten)
	if err != nil {
		panic(err)
	}
	return r
}

func shift(m Member, d time.Duration) Member {
	m = cloneMembers([]Member{m})[0]
	mv := func(s *Span) {
		s.Since = s.Since.Add(d)
		if !s.Open() {
			s.Until = s.Until.Add(d)
		}
	}
	mv(&m.Span)
	for i := range m.Keys {
		mv(&m.Keys[i].Span)
	}
	for i := range m.Agents {
		mv(&m.Agents[i].Span)
	}
	for i := range m.People {
		mv(&m.People[i].Span)
	}
	return m
}

// TestRuleAt72Hours pins the freshness bound: exactly 72 hours old passes.
func TestRuleAt72Hours(t *testing.T) {
	f := newFx(t)
	b := f.sign(t, f.base())
	if _, err := VerifyRoom(b, f.peerTrust(), VerifyCheck{Now: at(time.Hour + RecordMaxAge), Reader: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyRoom(b, f.peerTrust(), VerifyCheck{Now: at(time.Hour + RecordMaxAge + time.Nanosecond), Reader: true}); RecordRule(err) != 9 {
		t.Fatalf("%v, want rule 9", err)
	}
}

// TestFloor is rule 8: rev and cut never move back; an equal rev must be
// the same record.
func TestFloor(t *testing.T) {
	f := newFx(t)
	floorBytes := f.sign(t, f.base())
	floor := mustParse(t, floorBytes)
	chk := func() VerifyCheck { c := now(); c.Floor = floor; return c }
	verify := func(b []byte) error { _, err := VerifyRoom(b, f.peerTrust(), chk()); return err }

	if err := verify(floorBytes); err != nil {
		t.Fatalf("the floor itself: %v", err)
	}
	r := f.base()
	r.Rev = 6
	if err := verify(f.sign(t, r)); RecordRule(err) != 8 {
		t.Fatalf("lower rev: %v", err)
	}
	r = f.base()
	r.Name = "other"
	err := verify(f.sign(t, r))
	if RecordRule(err) != 8 || !errors.Is(err, ErrEqualRev) {
		t.Fatalf("equal rev, other content: %v", err)
	}
	if !errors.Is(err, ErrRecord) {
		t.Fatal("ErrEqualRev does not match ErrRecord")
	}
	r = f.base()
	r.Time = r.Time.Add(time.Second)
	if err := verify(f.sign(t, r)); !errors.Is(err, ErrEqualRev) {
		t.Fatalf("equal rev, new time only: %v", err)
	}
	r = f.base()
	r.Rev = 8
	if err := verify(f.sign(t, r)); err != nil {
		t.Fatalf("higher rev: %v", err)
	}
	// Cut moves back (B3): the floor has a raised cut.
	raised := f.base()
	raised.Rev, raised.Cut = 8, at(time.Minute)
	raised.Members = []Member{shift(raised.Members[0], 0)}
	raised.Members = append(raised.Members, Member{
		Instance: testUUID, Span: Span{Since: at(time.Minute)},
		Keys: []KeySpan{{Key: f.owner.PublicKey(), Span: Span{Since: at(time.Minute)}}},
	})
	floor = mustParse(t, f.sign(t, raised))
	r = f.base()
	r.Rev = 9
	if err := verify(f.sign(t, r)); RecordRule(err) != 8 || errors.Is(err, ErrEqualRev) {
		t.Fatalf("cut moves back: %v", err)
	}
	// A floor of another id.
	other := f.base()
	other.ID = ids.Room(testUUID, ids.NamedSlot("other"))
	floor = mustParse(t, f.sign(t, other))
	if err := verify(floorBytes); RecordRule(err) != 8 {
		t.Fatalf("floor of another id: %v", err)
	}
}

// TestEqualRevComparesDecoded: the digest covers the decoded signature, so
// a server cannot raise the equal-rev count by re-spelling it (the spelling
// itself is refused first).
func TestEqualRevComparesDecoded(t *testing.T) {
	f := newFx(t)
	a := mustParse(t, f.sign(t, f.base()))
	b := mustParse(t, f.sign(t, f.base()))
	if a.Digest() != b.Digest() || a.DigestHex() != b.DigestHex() || len(a.DigestHex()) != 64 {
		t.Fatal("one record, two digests")
	}
}

func TestSignRoomRefuses(t *testing.T) {
	f := newFx(t)
	if _, err := f.peer.SignRoom(f.base()); RecordRule(err) != 3 {
		t.Fatalf("not the owner: %v", err)
	}
	r := f.base()
	r.Members[1].Keys[0].Key = f.third.PublicKey()
	if _, err := f.owner.SignRoom(r); RecordRule(err) != 5 {
		t.Fatalf("another open key: %v", err)
	}
	r = f.base()
	r.Members[0], r.Members[1] = r.Members[1], r.Members[0]
	if _, err := f.owner.SignRoom(r); RecordRule(err) != 2 {
		t.Fatalf("out of order: %v", err)
	}
	r = f.base()
	r.Rev = MaxRev + 1
	if _, err := f.owner.SignRoom(r); RecordRule(err) != 1 {
		t.Fatalf("rev above 2^62: %v", err)
	}
	r = f.base()
	r.Rev = MaxRev
	if _, err := VerifyRoom(f.sign(t, r), f.peerTrust(), now()); err != nil {
		t.Fatalf("rev 2^62: %v", err)
	}
	r = f.base()
	r.Time = r.Time.In(time.FixedZone("x", 3600))
	b := f.sign(t, r)
	if !bytes.Contains(b, []byte(`"time":"2026-12-21T11:00:00.000000000Z"`)) {
		t.Fatalf("a time in another zone is not written in UTC: %s", b)
	}
	r = f.base()
	r.Time = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := f.owner.SignRoom(r); RecordRule(err) != 1 {
		t.Fatalf("a time that does not format back: %v", err)
	}
}

// bigRecord is the base record with the owner's person replaced by
// nPeople logins, padded until the signed JSON is exactly size bytes. The
// signature's length is fixed, so a dummy one measures it.
func bigRecord(t *testing.T, f fx, nPeople, size int) Record {
	t.Helper()
	r := f.base()
	r.V = RecordVersion
	r.Members[1].People = nil
	for i := 0; i < nPeople; i++ {
		r.Members[1].People = append(r.Members[1].People, PartySpan{Name: fmt.Sprintf("p%03d", i), Span: Span{Since: t0}})
	}
	r.Sig = make([]byte, ed25519.SignatureSize)
	d := size - len(r.Marshal())
	for i := range r.Members[1].People {
		p := &r.Members[1].People[i]
		add := min(ids.MaxLogin-len(p.Name), d)
		p.Name += strings.Repeat("a", add) // "p000aaa" still sorts before "p001"
		d -= add
	}
	if d != 0 {
		t.Fatalf("cannot pad to %d bytes", size)
	}
	r.Sig = nil
	return r
}

func TestRecordOfExactly16KiB(t *testing.T) {
	f := newFx(t)
	r := bigRecord(t, f, 62, MaxRecordBytes) // 62 people, 2 agents: 64 open
	b := f.sign(t, r)
	if len(b) != MaxRecordBytes {
		t.Fatalf("%d bytes", len(b))
	}
	if _, err := VerifyRoom(b, f.peerTrust(), now()); err != nil {
		t.Fatalf("a record of exactly 16 KiB: %v", err)
	}
	r = bigRecord(t, f, 62, MaxRecordBytes+1)
	if _, err := f.owner.SignRoom(r); RecordRule(err) != 1 {
		t.Fatalf("one byte more, SignRoom: %v", err)
	}
	over := forge(f.owner, r)
	if len(over) != MaxRecordBytes+1 {
		t.Fatalf("%d bytes", len(over))
	}
	if _, err := ParseRecord(over); RecordRule(err) != 1 {
		t.Fatalf("one byte more, ParseRecord: %v", err)
	}
}

// TestRecordAtEachListBound: each list at its bound is accepted, alone.
// All lists at their bounds at once are more than 16 KiB, so the size is
// the bound that binds first (TestAllListBoundsOverSize).
func TestRecordAtEachListBound(t *testing.T) {
	f := newFx(t)
	trust := f.serverTrust()
	for name, fn := range map[string]func(r *Record){
		"16 entries, 8 open": func(r *Record) {
			r.Members = manyMembers(16, 8, f)
			for _, m := range r.Members {
				if m.Instance != testUUID {
					trust.Pins[m.Instance] = f.third.PublicKey()
				}
			}
		},
		"4 key spans": func(r *Record) { r.Members[1].Keys = keySpans(4, f.owner.PublicKey()) },
		"128 party spans, 64 open": func(r *Record) {
			r.Members[1].Agents = parties(63, 63, "a") // with the peer's reviewer: 64 open
			r.Members[1].People = parties(64, 0, "p")
		},
	} {
		r := f.base()
		fn(&r)
		b := f.sign(t, r)
		if _, err := VerifyRoom(b, trust, now()); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		t.Logf("%s: %d bytes", name, len(b))
	}
}

func TestAllListBoundsOverSize(t *testing.T) {
	f := newFx(t)
	r := f.base()
	r.Members = manyMembers(16, 8, f)
	for i := range r.Members {
		m := &r.Members[i]
		if m.Instance == testUUID {
			m.Keys = keySpans(4, f.owner.PublicKey())
		} else if m.Open() {
			m.Keys = keySpans(4, f.third.PublicKey())
		} else {
			m.Keys = keySpans(4, f.third.PublicKey())[:3]
			m.Keys = append(m.Keys, KeySpan{Key: f.third.PublicKey(), Span: Span{Since: at(3 * time.Minute), Until: at(4 * time.Minute)}})
			m.Until = at(5 * time.Minute)
		}
		m.Agents, m.People = parties(8, 0, "a"), nil
		if m.Open() {
			m.Agents = parties(8, 8, "a")
		}
	}
	r.V, r.Sig = RecordVersion, make([]byte, 64)
	if err := r.check1(true); err != nil {
		t.Fatalf("not at the list bounds: %v", err)
	}
	if err := r.check2(); err != nil {
		t.Fatalf("shape: %v", err)
	}
	n := len(r.Marshal())
	t.Logf("all list bounds at once, short names: %d bytes", n)
	if n <= MaxRecordBytes {
		t.Fatalf("all list bounds fit in %d bytes: drop this test's claim", MaxRecordBytes)
	}
	if _, err := f.owner.SignRoom(r); RecordRule(err) != 1 {
		t.Fatalf("SignRoom: %v", err)
	}
}

// TestCanonicalInjection: no field can carry a delimiter, the signed bytes
// decode back to the record (so two records never share them), and every
// other JSON spelling is refused.
func TestCanonicalInjection(t *testing.T) {
	f := newFx(t)
	logins := []string{
		"k", "m", "a", "p", "-", "0", "1", // the line tags, the open mark and counts
		"op@example.com", "\u00e9@example.com", "e\u0301@example.com", // composed and decomposed: two logins
		"<x>&@example.com", `q"uote\@example.com`, "\U0001f600@example.com",
		strings.Repeat("a", ids.MaxLogin),
	}
	seen := map[string]string{}
	for _, l := range logins {
		r := f.base()
		r.Members[1].People = []PartySpan{{Name: l, Span: Span{Since: t0}}}
		b := f.sign(t, r)
		p, err := VerifyRoom(b, f.peerTrust(), now())
		if err != nil {
			t.Fatalf("login %q: %v", l, err)
		}
		if p.Members[1].People[0].Name != l {
			t.Fatalf("login %q came back as %q", l, p.Members[1].People[0].Name)
		}
		if err := checkSigningDecode(p); err != nil {
			t.Fatalf("login %q: %v", l, err)
		}
		sb := string(p.SigningBytes())
		if prev, ok := seen[sb]; ok {
			t.Fatalf("logins %q and %q sign the same bytes", prev, l)
		}
		seen[sb] = l
	}
	// The JSON may not spell a login another way: the escapes of the
	// characters encoding/json writes raw are refused.
	r := f.base()
	r.Members[1].People = []PartySpan{{Name: "<x>&\u00e9@example.com", Span: Span{Since: t0}}}
	b := f.sign(t, r)
	if !bytes.Contains(b, []byte("\"<x>&\u00e9@example.com\"")) {
		t.Fatalf("not written raw: %s", b)
	}
	for _, esc := range []string{`"\u003cx>&é@example.com"`, `"<x>\u0026é@example.com"`, `"<x>&\u00e9@example.com"`} {
		if _, err := ParseRecord(replace1(t, b, "\"<x>&\u00e9@example.com\"", esc)); RecordRule(err) != 2 {
			t.Fatalf("%s: %v, want rule 2", esc, err)
		}
	}
	// An agent and a person of one name are distinct parties.
	a := f.base()
	a.Members[1].Agents = []PartySpan{{Name: "op", Span: Span{Since: t0}}}
	a.Members[1].People = nil
	p := f.base()
	p.Members[1].Agents = nil
	p.Members[1].People = []PartySpan{{Name: "op", Span: Span{Since: t0}}}
	if bytes.Equal(mustParse(t, f.sign(t, a)).SigningBytes(), mustParse(t, f.sign(t, p)).SigningBytes()) {
		t.Fatal("an agent and a person of one name sign the same bytes")
	}
	// A party moved from one entry to the next changes the counts.
	x := f.base()
	x.Members[0].Agents = append(x.Members[0].Agents, PartySpan{Name: "zeta", Span: Span{Since: at(time.Minute)}})
	y := f.base()
	y.Members[1].Agents = append(y.Members[1].Agents, PartySpan{Name: "zeta", Span: Span{Since: at(time.Minute)}})
	if bytes.Equal(mustParse(t, f.sign(t, x)).SigningBytes(), mustParse(t, f.sign(t, y)).SigningBytes()) {
		t.Fatal("two memberships sign the same bytes")
	}
}

// checkSigningDecode parses the signed bytes back and compares them with r:
// if every record's signed bytes decode to that record, no two records
// share them.
func checkSigningDecode(r *Record) error {
	lines := strings.Split(string(r.SigningBytes()), "\n")
	if lines[len(lines)-1] != "" {
		return errors.New("no final newline")
	}
	lines = lines[:len(lines)-1]
	i := 0
	next := func() string {
		if i >= len(lines) {
			i++
			return "\x00"
		}
		i++
		return lines[i-1]
	}
	num := func() int {
		n, err := strconv.Atoi(next())
		if err != nil {
			return -1
		}
		return n
	}
	span := func() Span {
		s, _ := ParseSignedTime(next())
		u := next()
		if u == "-" {
			return Span{Since: s}
		}
		ut, _ := ParseSignedTime(u)
		return Span{Since: s, Until: ut}
	}
	if next()+"\n" != roomRecDomain {
		return errors.New("domain")
	}
	got := Record{}
	got.V = num()
	got.ID = next()
	got.Rev, _ = strconv.ParseUint(next(), 10, 64)
	got.Time, _ = ParseSignedTime(next())
	got.Cut, _ = ParseSignedTime(next())
	got.Deleted = next() == "1"
	nameHash := next()
	n := num()
	for range max(n, 0) {
		if next() != "m" {
			return errors.New("m")
		}
		m := Member{Instance: next(), Span: span()}
		nk, na, np := num(), num(), num()
		for range max(nk, 0) {
			if next() != "k" {
				return errors.New("k")
			}
			k, err := decodeB64(next(), ed25519.PublicKeySize)
			if err != nil {
				return err
			}
			m.Keys = append(m.Keys, KeySpan{Key: k, Span: span()})
		}
		for range max(na, 0) {
			if next() != "a" {
				return errors.New("a")
			}
			m.Agents = append(m.Agents, PartySpan{Name: next(), Span: span()})
		}
		for range max(np, 0) {
			if next() != "p" {
				return errors.New("p")
			}
			m.People = append(m.People, PartySpan{Name: next(), Span: span()})
		}
		got.Members = append(got.Members, m)
	}
	if i != len(lines) {
		return fmt.Errorf("%d lines left", len(lines)-i)
	}
	got.Name, got.Sig = r.Name, r.Sig
	if nameHash != textHash(r.Name) {
		return errors.New("name hash")
	}
	if !bytes.Equal(got.Marshal(), r.Marshal()) {
		return fmt.Errorf("decoded %s\nwant    %s", got.Marshal(), r.Marshal())
	}
	return nil
}

// TestSenderClass is the table of section 1.5 at the record.
func TestSenderClass(t *testing.T) {
	f := newFx(t)
	r := f.base()
	// peer: an old key, then its current key; third (unpinned by peer).
	r.Members[0].Keys = ownKeys(f)
	r.Members = append(r.Members, Member{
		Instance: thirdUUID, Span: Span{Since: t0},
		Keys: []KeySpan{{Key: f.third.PublicKey(), Span: Span{Since: t0}}},
	})
	sortMembers(r.Members)
	b := f.sign(t, r)

	peer := f.peerTrust()
	peer.Retired = retired(f, false)
	rec, err := VerifyRoom(b, peer, now())
	if err != nil {
		t.Fatal(err)
	}
	owner := f.ownerTrust()
	cases := []struct {
		name     string
		trust    Trust
		instance string
		at       time.Time
		want     Class
	}{
		{"own key, open span", peer, peerUUID, at(5 * time.Minute), ClassCurrent},
		{"own retired key", peer, peerUUID, at(90 * time.Second), ClassPast},
		{"owner's key at peer, open", peer, testUUID, at(5 * time.Minute), ClassCurrent},
		{"unpinned third at peer", peer, thirdUUID, at(5 * time.Minute), ClassUnverified},
		{"before cut", peer, testUUID, t0.Add(-time.Nanosecond), ClassDropped},
		{"no key span at the time", peer, peerUUID, at(30 * time.Second), ClassDropped},
		{"no entry", peer, "3d4e5f60-7182-4930-8b4c-6d7e8f901234", at(5 * time.Minute), ClassDropped},
		{"peer's old key at the owner, not in pin history", owner, peerUUID, at(90 * time.Second), ClassUnverified},
		{"peer's current key at the owner", owner, peerUUID, at(5 * time.Minute), ClassCurrent},
	}
	for _, c := range cases {
		if _, got := rec.SenderClass(c.trust, c.instance, c.at); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	// Forgotten (B2.2): the record still verifies; rows drop.
	peer.Retired = retired(f, true)
	if _, err := VerifyRoom(b, peer, now()); err != nil {
		t.Fatalf("forgotten: %v", err)
	}
	if _, got := rec.SenderClass(peer, peerUUID, at(90*time.Second)); got != ClassDropped {
		t.Fatalf("forgotten key: %v", got)
	}
	// A closed span of a trusted key is past.
	closed := f.base()
	closed.Members[0].Until = at(30 * time.Minute)
	closed.Members[0].Keys[0].Until = at(30 * time.Minute)
	closed.Members[0].Agents[0].Until = at(30 * time.Minute)
	cr := mustParse(t, f.sign(t, closed))
	if _, got := cr.SenderClass(f.peerTrust(), peerUUID, at(5*time.Minute)); got != ClassPast {
		t.Fatalf("own key, closed span: %v", got)
	}
	if _, got := cr.SenderClass(f.ownerTrust(), peerUUID, at(5*time.Minute)); got != ClassPast {
		t.Fatalf("pinned key, closed span: %v", got)
	}
	if k, got := cr.SenderClass(f.ownerTrust(), peerUUID, at(31*time.Minute)); got != ClassDropped || k != nil {
		t.Fatalf("after the span: %v", got)
	}
	for c, s := range map[Class]string{ClassDropped: "dropped", ClassUnverified: "unverified", ClassPast: "past", ClassCurrent: "current"} {
		if c.String() != s {
			t.Errorf("%d: %s", c, c)
		}
	}
}

// TestB1ForgedSender: a hostile owner lists an instance the reader does not
// pin with a key the owner holds, or adds a closed span with its own key to
// an instance the reader pins. Both are unverified (never current or past),
// unless the reader pinned that key once.
func TestB1ForgedSender(t *testing.T) {
	f := newFx(t)
	reader := f.peerTrust()

	// Z (third) listed with the owner's own key; peer does not pin Z.
	r := f.base()
	r.Members = append(r.Members, Member{
		Instance: thirdUUID, Span: Span{Since: t0},
		Keys:   []KeySpan{{Key: f.owner.PublicKey(), Span: Span{Since: t0}}},
		People: []PartySpan{{Name: "op@example.com", Span: Span{Since: t0}}},
	})
	sortMembers(r.Members)
	rec, err := VerifyRoom(f.sign(t, r), reader, now())
	if err != nil {
		t.Fatalf("the record itself verifies (its rows are classed): %v", err)
	}
	key, class := rec.SenderClass(reader, thirdUUID, at(5*time.Minute))
	if class != ClassUnverified || !key.Equal(f.owner.PublicKey()) {
		t.Fatalf("forged sender: %v", class)
	}

	// Z pinned by the reader: an owner-made closed span before Z's real key.
	reader.Pins[thirdUUID] = f.third.PublicKey()
	r = f.base()
	r.Members = append(r.Members, Member{
		Instance: thirdUUID, Span: Span{Since: t0},
		Keys: []KeySpan{
			{Key: f.owner.PublicKey(), Span: Span{Since: t0, Until: at(10 * time.Minute)}},
			{Key: f.third.PublicKey(), Span: Span{Since: at(10 * time.Minute)}},
		},
	})
	sortMembers(r.Members)
	rec, err = VerifyRoom(f.sign(t, r), reader, now())
	if err != nil {
		t.Fatal(err)
	}
	if _, c := rec.SenderClass(reader, thirdUUID, at(5*time.Minute)); c != ClassUnverified {
		t.Fatalf("owner-made past of a pinned instance: %v", c)
	}
	if _, c := rec.SenderClass(reader, thirdUUID, at(15*time.Minute)); c != ClassCurrent {
		t.Fatalf("its current key: %v", c)
	}
	// The same span is past when the reader once pinned that key.
	h, err := PinHistory{}.Observe(t0, []Pin{{ID: thirdUUID, Key: f.owner.PublicKey()}})
	if err != nil {
		t.Fatal(err)
	}
	h, _ = h.Observe(at(10*time.Minute), []Pin{{ID: thirdUUID, Key: f.third.PublicKey()}})
	reader.PinHistory = h
	if _, c := rec.SenderClass(reader, thirdUUID, at(5*time.Minute)); c != ClassPast {
		t.Fatalf("a key in pin history: %v", c)
	}
	// The open key of a pinned instance is never the owner's choice.
	r.Members[1].Keys[1].Key = f.old.PublicKey()
	if _, err := VerifyRoom(f.sign(t, r), reader, now()); RecordRule(err) != 6 {
		t.Fatalf("owner-chosen open key of a pinned instance: %v", err)
	}
}

// TestB3ReopenAfterTombstone: rows of a deleted room never come back after
// a reopen, because cut never moves back; a dropped span hides rows.
func TestB3ReopenAfterTombstone(t *testing.T) {
	f := newFx(t)
	reader := f.peerTrust()
	v := func(b []byte, floor *Record, nowAt time.Time) (*Record, error) {
		return VerifyRoom(b, reader, VerifyCheck{Now: nowAt, Floor: floor, Reader: true})
	}
	first, err := v(f.sign(t, f.base()), nil, at(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	oldRow := at(20 * time.Minute)
	if _, c := first.SenderClass(reader, testUUID, oldRow); c != ClassCurrent {
		t.Fatalf("the row before deletion: %v", c)
	}
	tomb, err := v(f.sign(t, NewTombstone(f.id, 8, at(2*time.Hour), f.owner.PublicKey())), first, at(2*time.Hour))
	if err != nil {
		t.Fatalf("tombstone: %v", err)
	}
	// Reopen with the old spans and old cut: refused (cut moves back, and
	// spans before the floor's cut cannot be listed under it).
	again := f.base()
	again.Rev, again.Time = 9, at(3*time.Hour)
	if _, err := v(f.sign(t, again), tomb, at(3*time.Hour)); RecordRule(err) != 8 {
		t.Fatalf("reopen with the old cut: %v", err)
	}
	// Reopen properly: cut kept at the tombstone's time.
	again.Cut = tomb.Cut
	for i := range again.Members {
		again.Members[i] = shift(again.Members[i], 2*time.Hour)
	}
	reopened, err := v(f.sign(t, again), tomb, at(3*time.Hour))
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if _, c := reopened.SenderClass(reader, testUUID, oldRow); c != ClassDropped {
		t.Fatalf("an old row after the reopen: %v", c)
	}
	if reopened.PartyAt(ids.Party{Kind: ids.KindAgent, Instance: testUUID, Name: "scheduler"}, oldRow) {
		t.Fatal("an old row's party holds after the reopen")
	}
	// A dropped span hides the row (its party has no span) but does not
	// remove it: it still lies after cut.
	sched := ids.Party{Kind: ids.KindAgent, Instance: testUUID, Name: "ci-fixer"}
	rowAt := at(10 * time.Minute)
	if !first.PartyAt(sched, rowAt) {
		t.Fatal("ci-fixer had a span")
	}
	dropped := f.base()
	dropped.Rev, dropped.Time = 8, at(70*time.Minute)
	dropped.Members[1].Agents = dropped.Members[1].Agents[1:]
	d, err := v(f.sign(t, dropped), first, at(70*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if d.PartyAt(sched, rowAt) || len(d.PartySpans(sched)) != 0 {
		t.Fatal("a dropped span still holds")
	}
	if _, c := d.SenderClass(reader, testUUID, rowAt); c == ClassDropped {
		t.Fatal("a dropped span removed the row: only cut removes")
	}
}

// TestB2SystemRows: the owner's system party has rows only while no other
// instance has an open span, inside its own spans (B2.3).
func TestB2SystemRows(t *testing.T) {
	f := newFx(t)
	solo := f.base()
	solo.Members = solo.Members[1:]
	r := mustParse(t, f.sign(t, solo))
	if !r.SystemRowAllowed(testUUID, at(5*time.Minute)) {
		t.Fatal("a system row in a room of the owner alone")
	}
	if r.SystemRowAllowed(peerUUID, at(5*time.Minute)) {
		t.Fatal("a system row from another instance")
	}
	if r.SystemRowAllowed(testUUID, t0.Add(-time.Second)) {
		t.Fatal("a system row before cut")
	}
	shared := mustParse(t, f.sign(t, f.base()))
	if shared.SystemRowAllowed(testUUID, at(5*time.Minute)) {
		t.Fatal("a system row in a shared room")
	}
	// The peer left: the room is the owner's alone again.
	left := f.base()
	left.Members[0].Until = at(30 * time.Minute)
	left.Members[0].Keys[0].Until = at(30 * time.Minute)
	left.Members[0].Agents[0].Until = at(30 * time.Minute)
	if !mustParse(t, f.sign(t, left)).SystemRowAllowed(testUUID, at(40*time.Minute)) {
		t.Fatal("a system row after the other instance left")
	}
	tomb := mustParse(t, f.sign(t, NewTombstone(f.id, 9, at(time.Hour), f.owner.PublicKey())))
	if tomb.SystemRowAllowed(testUUID, at(time.Hour)) {
		t.Fatal("a system row in a tombstone")
	}
	// Outside the owner's key spans.
	keys := f.base()
	keys.Members = keys.Members[1:]
	keys.Members[0].Since = t0
	keys.Members[0].Keys[0].Since = at(10 * time.Minute)
	if mustParse(t, f.sign(t, keys)).SystemRowAllowed(testUUID, at(5*time.Minute)) {
		t.Fatal("a system row outside the owner's key spans")
	}
}

// TestB2ImportRecord: the importer's record has cut and since at the oldest
// imported row, and a party config no longer has gets a closed span; the
// imported rows lie inside them, and nothing before cut does (B2.4).
func TestB2ImportRecord(t *testing.T) {
	f := newFx(t)
	oldest := time.Date(2025, 3, 1, 9, 0, 0, 0, time.UTC)
	r := Record{
		ID: ids.Room(testUUID, ids.DirectSlot("scheduler", "Op@Example.com")), Rev: 1, Time: at(0), Cut: oldest,
		Members: []Member{{
			Instance: testUUID, Span: Span{Since: oldest},
			Keys: []KeySpan{{Key: f.owner.PublicKey(), Span: Span{Since: oldest}}},
			Agents: []PartySpan{
				{Name: "gone", Span: Span{Since: oldest, Until: at(0)}},
				{Name: "scheduler", Span: Span{Since: oldest}},
			},
			People: []PartySpan{{Name: "op@example.com", Span: Span{Since: oldest}}},
		}},
	}
	rec, err := VerifyRoom(f.sign(t, r), f.ownerTrust(), VerifyCheck{Now: at(0)})
	if err != nil {
		t.Fatal(err)
	}
	row := oldest.Add(time.Hour)
	if !rec.PartyAt(ids.Party{Kind: ids.KindUser, Instance: testUUID, Name: "op@example.com"}, row) ||
		!rec.PartyAt(ids.Party{Kind: ids.KindAgent, Instance: testUUID, Name: "gone"}, row) {
		t.Fatal("an imported row's party has no span")
	}
	if rec.PartyOpen(ids.Party{Kind: ids.KindAgent, Instance: testUUID, Name: "gone"}) {
		t.Fatal("a party config no longer has is open")
	}
	if _, c := rec.SenderClass(f.ownerTrust(), testUUID, oldest.Add(-time.Nanosecond)); c != ClassDropped {
		t.Fatalf("a row before the oldest imported: %v", c)
	}
}

// TestB6RetiredKeyIsPast: a row dated inside an own retired key's span is
// past, never current, whatever it claims (the agent side is W3's).
func TestB6RetiredKeyIsPast(t *testing.T) {
	f := newFx(t)
	r := f.base()
	r.Members[0].Keys = ownKeys(f)
	tr := f.peerTrust()
	tr.Retired = retired(f, false)
	rec, err := VerifyRoom(f.sign(t, r), tr, now())
	if err != nil {
		t.Fatal(err)
	}
	k, c := rec.SenderClass(tr, peerUUID, at(90*time.Second))
	if c != ClassPast || !k.Equal(f.old.PublicKey()) {
		t.Fatalf("retired key: %v", c)
	}
}

func TestPartyQueries(t *testing.T) {
	f := newFx(t)
	r := mustParse(t, f.sign(t, f.base()))
	ci := ids.Party{Kind: ids.KindAgent, Instance: testUUID, Name: "ci-fixer"}
	op := ids.Party{Kind: ids.KindUser, Instance: testUUID, Name: "op@example.com"}
	sys := ids.Party{Kind: ids.KindSystem, Instance: testUUID}
	switch {
	case r.PartyOpen(ci) || !r.PartyAt(ci, at(29*time.Minute)) || r.PartyAt(ci, at(30*time.Minute)):
		t.Fatal("ci-fixer's closed span")
	case !r.PartyOpen(op) || !r.PartyAt(op, at(100*time.Hour)):
		t.Fatal("the person's open span")
	case r.PartyOpen(sys) || r.PartyAt(sys, at(time.Minute)) || r.PartySpans(sys) != nil:
		t.Fatal("the system party has no span")
	case r.PartyOpen(ids.Party{Kind: ids.KindAgent, Instance: thirdUUID, Name: "x"}):
		t.Fatal("a party of no entry")
	}
	if got := r.OpenInstances(); len(got) != 2 || got[0] != peerUUID {
		t.Fatalf("OpenInstances = %v", got)
	}
	if k, ok := r.KeyAt(peerUUID, at(30*time.Second)); ok {
		t.Fatalf("a key before the entry: %v", k)
	}
}
