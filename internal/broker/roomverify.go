package broker

// Messages against a room record (design 2.4): one check for every row a
// reader takes from the chat server, own rows and rows of other instances
// alike, answering the class of 1.5. acceptRow uses it for every room on
// records (own, and of other owners), and the feed (roomsfeed.go) for
// every row it may deliver.

import (
	"time"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
)

// msgVerdict is what verifyMessage says of one row.
type msgVerdict struct {
	// Class is how far the reader trusts the row's sender key. Dropped rows
	// are counted, never shown.
	Class identity.Class
	// From is the sender, parsed (zero when dropped).
	From ids.Party
	// Tier is the signed tier of a row of this instance in class current;
	// it is "" for a row of any other instance, whatever that row signed
	// (who counts as an operator there comes from this instance's config,
	// 1.3, 1.4), and for a row of class past or unverified (B6).
	Tier string
	// SpanOpen reports whether the sender's party span is open in rec now.
	// Class current says only that a span of the sender held the row's
	// time; a caller that admits a row as an operator's or delivers it to
	// an agent also wants the sender to be a member now.
	SpanOpen bool
	// System and Imported say what kind of row passed.
	System, Imported bool
	// Why names the check a dropped row failed, for the drop count; "" when
	// the row passed.
	Why string
}

// forAgents reports whether an agent may see the row: only a current row,
// and never an imported one. Past and unverified rows are page-only,
// whatever tier they carry.
func (v msgVerdict) forAgents() bool { return v.Class == identity.ClassCurrent && !v.Imported }

// shown reports whether a person may see the row on the page.
func (v msgVerdict) shown() bool { return v.Class != identity.ClassDropped }

// unverifiedMark reports whether the page marks the row "sender not pinned
// here".
func (v msgVerdict) unverifiedMark() bool { return v.Class == identity.ClassUnverified }

func dropRow(why string) msgVerdict { return msgVerdict{Class: identity.ClassDropped, Why: why} }

// verifyMessage checks the row m against rec, the room's record, which has
// already passed identity.VerifyRoom with the same trust t (the reader's
// own key, retired keys, current pins and pin history), at the reader's
// clock now. It requires: m is of rec's room, which is not a tombstone;
// m.Time is not before cut and not more than identity.RecordSkew after
// now (the server's own time check is not trusted); the form of the row's
// kind; the sender's instance is the message id's; the sender has a party
// span that holds m.Time (a system row: the owner's system party in a room
// with no other member instance, 2.4); every addressee has a span that
// holds m.Time; a key span of the sender's entry holds m.Time and the
// signature verifies with that key. The class is SenderClass's; an
// imported row is always past.
//
// The spans checked are the sender's party span, the addressees' party
// spans and the sender instance's key span, each at m.Time, open or
// closed. So class current means a span of the sender held m.Time, not
// that it holds now (see SpanOpen), and not that the sender's instance
// span is open now. The caller still filters States (own agents, a valid
// state, at most msgstore's bound) as checkMessage did.
func verifyMessage(rec *identity.Record, t identity.Trust, m msgstore.Message, now time.Time) msgVerdict {
	switch {
	case rec == nil:
		return dropRow("no record")
	case m.Room != rec.ID:
		return dropRow("room")
	case rec.Deleted:
		return dropRow("deleted room")
	case m.Time.Before(rec.Cut):
		return dropRow("before cut")
	case m.Time.After(now.Add(identity.RecordSkew)):
		return dropRow("future")
	case m.Sig == "":
		return dropRow("unsigned")
	case len(m.To) > msgstore.MaxParties:
		return dropRow("addressees")
	case msgstore.CheckText(m.Text, msgstore.MaxText) != nil:
		return dropRow("text")
	}
	from, ok := ids.ParseParty(m.From)
	if !ok {
		return dropRow("sender")
	}
	if inst, ok := ids.MessageInstance(m.ID); !ok || inst != from.Instance {
		return dropRow("message id")
	}
	switch m.Tier {
	case "", rooms.TierOperator, rooms.TierContact:
	default:
		return dropRow("tier")
	}
	for _, to := range m.To {
		p, ok := ids.ParseParty(to)
		if !ok || p.Kind == ids.KindSystem || !rec.PartyAt(p, m.Time) {
			return dropRow("addressee")
		}
	}
	if m.Imported {
		return verifyImported(rec, t, m, from)
	}
	v := msgVerdict{From: from}
	switch m.Kind {
	case msgstore.KindMsg:
		if from.Kind != ids.KindAgent && from.Kind != ids.KindUser {
			return dropRow("sender")
		}
		if !rec.PartyAt(from, m.Time) {
			return dropRow("sender span")
		}
	case msgstore.KindSystem:
		if from.Kind != ids.KindSystem || m.Tier != "" {
			return dropRow("system form")
		}
		if !rec.SystemRowAllowed(from.Instance, m.Time) {
			return dropRow("system row")
		}
		v.System = true
	default:
		return dropRow("kind")
	}
	key, class := rec.SenderClass(t, from.Instance, m.Time)
	if class == identity.ClassDropped {
		return dropRow("key")
	}
	if !identity.VerifyMessage(key, identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To,
		Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text}, m.Sig) {
		return dropRow("signature")
	}
	v.Class = class
	v.SpanOpen = rec.PartyOpen(from)
	if class == identity.ClassCurrent && t.Self != "" && from.Instance == t.Self {
		v.Tier = m.Tier
	}
	return v
}

// verifyImported is the imported 1.x row: the import form, signed by the
// reader's own key (in memory or retired, not forgotten), in a room the
// reader owns, by a party with a span that holds its time. Always past.
func verifyImported(rec *identity.Record, t identity.Trust, m msgstore.Message, from ids.Party) msgVerdict {
	switch {
	case m.Kind != "" || m.Tier != "" || len(m.To) != 0:
		return dropRow("import form")
	case from.Kind != ids.KindAgent && from.Kind != ids.KindUser:
		return dropRow("import form")
	case t.Self == "" || rec.Owner() != t.Self || from.Instance != t.Self:
		return dropRow("import of another instance")
	case !rec.PartyAt(from, m.Time):
		return dropRow("sender span")
	}
	key, class := rec.SenderClass(t, t.Self, m.Time)
	if class != identity.ClassCurrent && class != identity.ClassPast {
		return dropRow("key")
	}
	if !identity.VerifyImport(key, identity.ImportFields{ID: m.ID, Room: m.Room, From: m.From, Time: m.Time, Text: m.Text}, m.Sig) {
		return dropRow("signature")
	}
	return msgVerdict{Class: identity.ClassPast, From: from, Imported: true}
}

// rowReadable reports whether reader may read a row dated at in the room of
// rec: an operator of the owner (operator says the caller's config counts
// the login so) reads every row from cut; any other party reads only rows
// inside its own spans. A reader's first-seen bound in another owner's
// room is the caller's to apply on top.
func rowReadable(rec *identity.Record, reader ids.Party, operator bool, at time.Time) bool {
	if rec == nil || rec.Deleted || at.Before(rec.Cut) {
		return false
	}
	if operator && reader.Kind == ids.KindUser && reader.Instance == rec.Owner() {
		return true
	}
	return rec.PartyAt(reader, at)
}

// contactWithOthers reports whether rec holds a contact of self (an open
// span of a login isContact names, in self's open entry) while another
// member instance has an open span. Such a record is refused: by the owner
// before it signs, and by every reader (1.4). A closed span is history: a
// login made a contact after it joined a shared room has its span closed
// (ownParties leaves it out), and that record is signed.
func contactWithOthers(rec *identity.Record, self string, isContact func(login string) bool) bool {
	m, ok := rec.Entry(self)
	if !ok || !m.Open() || len(rec.OpenInstances()) < 2 {
		return false
	}
	for _, p := range m.People {
		if p.Open() && isContact(p.Name) {
			return true
		}
	}
	return false
}
