package broker

import (
	"crypto/ed25519"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/state"
)

// rcT0 is the start of every room core test's clock.
var rcT0 = time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

func rcAt(d time.Duration) time.Time { return rcT0.Add(d) }

// rcIdentity is a fresh instance identity in its own state directory. The
// directory is returned so a test can rotate the key.
func rcIdentity(t *testing.T) (*identity.Identity, string, string) {
	t.Helper()
	dir := t.TempDir()
	inst, err := state.State{Dir: dir}.EnsureInstanceID()
	if err != nil {
		t.Fatal(err)
	}
	held, err := identity.Lock(identity.Dir(dir))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Unlock()
	id, err := identity.Create(held, inst)
	if err != nil {
		t.Fatal(err)
	}
	return id, identity.Dir(dir), inst
}

// rotated is id with a new key under the same UUID; id keeps the old one.
func rotated(t *testing.T, dir, inst string) *identity.Identity {
	t.Helper()
	n, err := identity.Rotate(dir, inst)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func agentP(inst, name string) ids.Party {
	return ids.Party{Kind: ids.KindAgent, Instance: inst, Name: name}
}
func userP(inst, login string) ids.Party {
	return ids.Party{Kind: ids.KindUser, Instance: inst, Name: login}
}
func systemP(inst string) ids.Party { return ids.Party{Kind: ids.KindSystem, Instance: inst} }

// signedRow is a row of room from party from, signed by signer in the
// message form.
func signedRow(t *testing.T, signer *identity.Identity, room string, from ids.Party, kind, tier string, at time.Time, to ...ids.Party) msgstore.Message {
	t.Helper()
	id, err := ids.NewMessage(from.Instance)
	if err != nil {
		t.Fatal(err)
	}
	m := msgstore.Message{ID: id, Room: room, From: from.String(), Kind: kind, Tier: tier, Time: at, Text: "hello"}
	for _, p := range to {
		m.To = append(m.To, p.String())
	}
	m.Sig = signer.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To,
		Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text})
	return m
}

// importedRow is an imported 1.x row signed in the import form.
func importedRow(t *testing.T, signer *identity.Identity, room string, from ids.Party, at time.Time) msgstore.Message {
	t.Helper()
	m := msgstore.Message{ID: ids.ImportedMessage(from.Instance, room, at.String()), Room: room, From: from.String(),
		Time: at, Text: "old", Imported: true}
	m.Sig = signer.SignImport(identity.ImportFields{ID: m.ID, Room: m.Room, From: m.From, Time: m.Time, Text: m.Text})
	return m
}

// signVerified signs r with owner and verifies it as reader trust sees it
// at now.
func signVerified(t *testing.T, owner *identity.Identity, r identity.Record, trust identity.Trust, now time.Time) *identity.Record {
	t.Helper()
	b, err := owner.SignRoom(r)
	if err != nil {
		t.Fatal(err)
	}
	out, err := identity.VerifyRoom(b, trust, identity.VerifyCheck{Now: now, Reader: true})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func keySpan(k ed25519.PublicKey, since, until time.Time) identity.KeySpan {
	return identity.KeySpan{Key: k, Span: identity.Span{Since: since, Until: until}}
}

func party(name string, since, until time.Time) identity.PartySpan {
	return identity.PartySpan{Name: name, Span: identity.Span{Since: since, Until: until}}
}

func sortMembers(ms []identity.Member) []identity.Member {
	for i := 1; i < len(ms); i++ {
		for j := i; j > 0 && ms[j].Instance < ms[j-1].Instance; j-- {
			ms[j], ms[j-1] = ms[j-1], ms[j]
		}
	}
	return ms
}

// verifyMsg is verifyMessage at a reader clock well after every test row.
func verifyMsg(rec *identity.Record, t identity.Trust, m msgstore.Message) msgVerdict {
	return verifyMessage(rec, t, m, rcAt(240*time.Hour))
}
