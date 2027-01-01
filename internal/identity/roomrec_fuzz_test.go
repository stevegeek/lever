package identity

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/ids"
)

// FuzzParseRecord: the parser never panics, refuses with a numbered rule,
// and accepts only bytes that are the canonical form of what it returns,
// whose signed bytes decode back to the record. VerifyRoom agrees with it.
func FuzzParseRecord(f *testing.F) {
	for _, name := range []string{"roomrec.json.golden", "roomrec-tombstone.json.golden"} {
		b, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
		f.Add(bytes.Replace(b, []byte(`"rev":`), []byte(`"rev": `), 1))
		f.Add(b[:len(b)/2])
	}
	f.Add([]byte(`{}`))
	f.Add([]byte(`{"v":1,"id":"","rev":1,"time":"","cut":"","name":"","deleted":false,"members":[],"sig":""}`))
	fx := newFx(f)
	trusts := []Trust{fx.ownerTrust(), fx.peerTrust(), fx.serverTrust()}
	f.Fuzz(func(t *testing.T, data []byte) {
		r, err := ParseRecord(data)
		if err != nil {
			if !errors.Is(err, ErrRecord) || RecordRule(err) < 1 || RecordRule(err) > 3 {
				t.Fatalf("refusal without a rule of 1 to 3: %v", err)
			}
			return
		}
		if !bytes.Equal(r.Marshal(), data) {
			t.Fatalf("accepted bytes that are not canonical:\n%q\n%q", data, r.Marshal())
		}
		if err := checkSigningDecode(r); err != nil {
			t.Fatalf("signed bytes do not decode to the record: %v", err)
		}
		for _, tr := range trusts {
			v, err := VerifyRoom(data, tr, VerifyCheck{Now: r.Time, Reader: true})
			if err != nil {
				if RecordRule(err) < 4 {
					t.Fatalf("VerifyRoom refuses by rule %d what ParseRecord accepts", RecordRule(err))
				}
				continue
			}
			if v.Digest() != r.Digest() {
				t.Fatal("VerifyRoom and ParseRecord disagree")
			}
		}
	})
}

// FuzzCanonical: a record the owner signs parses back to the same bytes,
// its signed bytes decode back to it, it verifies, and any one changed byte
// is refused. spans gives the agent spans%8 earlier closed spans of the
// same name, and the peer (when present) a closed key span before its
// open one.
func FuzzCanonical(f *testing.F) {
	f.Add("named/review", uint64(7), int64(0), int64(time.Hour), "review", "scheduler", "op@example.com", int64(time.Minute), false, true, uint16(10), uint8(0))
	f.Add("direct/a/b", uint64(MaxRev), int64(-1), int64(0), "", "a", "-", int64(0), true, false, uint16(0), uint8(0))
	f.Add("x", uint64(1), int64(1<<40), int64(1), "a-b", "k", "\n", int64(-5), false, true, uint16(500), uint8(0))
	// Several spans: one name with several spans, and several keys.
	f.Add("named/review", uint64(9), int64(0), int64(time.Hour), "review", "scheduler", "op@example.com", int64(time.Minute), false, true, uint16(77), uint8(3))
	f.Add("named/review", uint64(2), int64(0), int64(2*time.Hour), "", "w", "op@example.com", int64(0), false, true, uint16(901), uint8(7))
	f.Add("direct/a/b", uint64(3), int64(0), int64(time.Hour), "", "a", "b@x", int64(time.Second), false, false, uint16(3), uint8(5))
	f.Add("named/review", uint64(4), int64(0), int64(time.Second), "", "a", "b@x", int64(0), false, true, uint16(3), uint8(6))
	fx := newFx(f)
	f.Fuzz(func(t *testing.T, slot string, rev uint64, tm, back int64, name, agent, login string, closeAfter int64, deleted, peer bool, flip uint16, spans uint8) {
		when := t0.Add(time.Duration(tm))
		if back < 0 {
			back = -back
		}
		cut := when.Add(-time.Duration(back))
		r := Record{ID: ids.Room(testUUID, slot), Rev: rev, Time: when, Cut: cut, Name: name, Deleted: deleted}
		own := Member{
			Instance: testUUID, Span: Span{Since: cut},
			Keys:   []KeySpan{{Key: fx.owner.PublicKey(), Span: Span{Since: cut}}},
			Agents: []PartySpan{{Name: agent, Span: Span{Since: cut}}},
			People: []PartySpan{{Name: login, Span: Span{Since: cut}}},
		}
		if closeAfter != 0 {
			own.People[0].Until = cut.Add(time.Duration(closeAfter))
		}
		if n := int(spans % 8); n > 0 {
			own.Agents = nil
			for k := 0; k < n; k++ {
				from := cut.Add(time.Duration(2*k) * time.Minute)
				own.Agents = append(own.Agents, PartySpan{Name: agent, Span: Span{Since: from, Until: from.Add(time.Minute)}})
			}
			own.Agents = append(own.Agents, PartySpan{Name: agent, Span: Span{Since: cut.Add(time.Duration(2*n) * time.Minute)}})
		}
		r.Members = []Member{own}
		if peer {
			pm := Member{
				Instance: peerUUID, Span: Span{Since: cut},
				Keys: []KeySpan{{Key: fx.peer.PublicKey(), Span: Span{Since: cut}}},
			}
			if spans > 0 {
				pm.Keys = []KeySpan{
					{Key: fx.old.PublicKey(), Span: Span{Since: cut, Until: cut.Add(time.Minute)}},
					{Key: fx.peer.PublicKey(), Span: Span{Since: cut.Add(time.Minute)}},
				}
			}
			r.Members = append([]Member{pm}, r.Members...)
		}
		b, err := fx.owner.SignRoom(r)
		if err != nil {
			if !errors.Is(err, ErrRecord) || RecordRule(err) < 1 || RecordRule(err) > 5 {
				t.Fatalf("SignRoom refusal without a rule: %v", err)
			}
			return
		}
		p, err := ParseRecord(b)
		if err != nil {
			t.Fatalf("a signed record does not parse: %v\n%s", err, b)
		}
		if !bytes.Equal(p.Marshal(), b) {
			t.Fatal("Marshal(ParseRecord(b)) != b")
		}
		r.V = RecordVersion
		if !bytes.Equal(p.SigningBytes(), r.SigningBytes()) {
			t.Fatal("the signed bytes changed in a round trip")
		}
		if err := checkSigningDecode(p); err != nil {
			t.Fatal(err)
		}
		chk := VerifyCheck{Now: when}
		if _, err := VerifyRoom(b, fx.ownerTrust(), chk); err != nil {
			t.Fatalf("the owner's record does not verify: %v", err)
		}
		m := bytes.Clone(b)
		m[int(flip)%len(m)] ^= 1 << (flip % 7)
		if _, err := VerifyRoom(m, fx.ownerTrust(), chk); err == nil {
			t.Fatalf("a changed byte verifies:\n%s\n%s", b, m)
		}
	})
}
