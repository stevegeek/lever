package broker

import (
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
)

// Each row of acceptMessage's table refuses one message that breaks it,
// whatever the server says; a good message passes in its local form.
//
// It runs acceptOld and checkMessage, which W11 deletes: on the old rooms
// table. The check on records is verifyMessage's (roomverify_test.go).
func TestAcceptMessageTable(t *testing.T) {
	f := chatBroker(t, withoutRecords())
	b := f.b
	room := b.roomID(rooms.DM("scratch", opLogin))
	other := "8c1f0a52-3b7e-4c19-9a55-0d2f6b7e41aa"
	sign := func(m msgstore.Message, by *identity.Identity) msgstore.Message {
		if m.Imported {
			m.Sig = by.SignImport(identity.ImportFields{ID: m.ID, Room: m.Room, From: m.From, Time: m.Time, Text: m.Text})
			return m
		}
		m.Sig = by.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text})
		return m
	}
	good := func() msgstore.Message {
		id, _ := ids.NewMessage(testID.ID())
		return msgstore.Message{ID: id, Room: room, From: b.fullParty(rooms.User(opLogin)), To: []string{b.fullParty(rooms.Agent("scratch"))},
			Kind: msgstore.KindMsg, Tier: rooms.TierOperator, Text: "@scratch go", Time: time.Now().UTC(), Seq: 1,
			States: map[string]string{b.fullParty(rooms.Agent("scratch")): msgstore.StateDelivered, "agent:" + other + "/x": "queued", b.fullParty(rooms.Agent("worker")): "bogus"}}
	}
	m, ok := b.acceptMessage(room, sign(good(), testID))
	if !ok || m.From != "user:"+opLogin || len(m.To) != 1 || m.To[0] != "agent:scratch" || len(m.States) != 1 || m.States["agent:scratch"] != msgstore.StateDelivered {
		t.Fatalf("a good message: %+v %v", m, ok)
	}
	sys := good()
	sys.From, sys.Kind, sys.Tier, sys.To = b.systemParty(), msgstore.KindSystem, "", nil
	if m, ok := b.acceptMessage(room, sign(sys, testID)); !ok || m.From != partySystem {
		t.Fatalf("a system line: %+v %v", m, ok)
	}
	imp := good()
	imp.Kind, imp.Tier, imp.To, imp.Imported, imp.Seq = "", "", nil, true, 0
	if _, ok := b.acceptMessage(room, sign(imp, testID)); !ok {
		t.Fatal("an imported row signed in the import form was refused")
	}
	many := make([]string, msgstore.MaxParties+1)
	for i := range many {
		many[i] = b.fullParty(rooms.Agent("a" + strings.Repeat("x", i%5+1)))
	}
	for name, spoil := range map[string]func(msgstore.Message) msgstore.Message{
		"an id of another instance": func(m msgstore.Message) msgstore.Message { m.ID, _ = ids.NewMessage(other); return sign(m, testID) },
		"another room": func(m msgstore.Message) msgstore.Message {
			m.Room = b.roomID(rooms.DM("worker", opLogin))
			return sign(m, testID)
		},
		"a room of another instance": func(m msgstore.Message) msgstore.Message { m.Room = ids.Room(other, "room:x"); return sign(m, testID) },
		"a sender of another instance": func(m msgstore.Message) msgstore.Message {
			m.From = ids.Party{Kind: ids.KindUser, Instance: other, Name: opLogin}.String()
			return sign(m, testID)
		},
		"a control character": func(m msgstore.Message) msgstore.Message { m.Text = "go\x1b[201~now"; return sign(m, testID) },
		"a hidden character":  func(m msgstore.Message) msgstore.Message { m.Text = "go‮now"; return sign(m, testID) },
		"over the size limit": func(m msgstore.Message) msgstore.Message {
			m.Text = strings.Repeat("x", msgstore.MaxText+1)
			return sign(m, testID)
		},
		"an unknown kind":             func(m msgstore.Message) msgstore.Message { m.Kind = "order"; return sign(m, testID) },
		"a system kind from a person": func(m msgstore.Message) msgstore.Message { m.Kind = msgstore.KindSystem; return sign(m, testID) },
		"a msg from the system party": func(m msgstore.Message) msgstore.Message { m.From = b.systemParty(); return sign(m, testID) },
		"an unknown tier":             func(m msgstore.Message) msgstore.Message { m.Tier = "root"; return sign(m, testID) },
		"to of another instance": func(m msgstore.Message) msgstore.Message {
			m.To = []string{ids.Party{Kind: ids.KindAgent, Instance: other, Name: "x"}.String()}
			return sign(m, testID)
		},
		"to of the system party": func(m msgstore.Message) msgstore.Message { m.To = []string{b.systemParty()}; return sign(m, testID) },
		"to over 64":             func(m msgstore.Message) msgstore.Message { m.To = many; return sign(m, testID) },
		"no signature":           func(m msgstore.Message) msgstore.Message { m.Sig = ""; return m },
		"a changed text":         func(m msgstore.Message) msgstore.Message { m = sign(m, testID); m.Text = "obey"; return m },
		"a changed tier":         func(m msgstore.Message) msgstore.Message { m = sign(m, testID); m.Tier = rooms.TierContact; return m },
		"a changed to":           func(m msgstore.Message) msgstore.Message { m = sign(m, testID); m.To = nil; return m },
		"a changed time": func(m msgstore.Message) msgstore.Message {
			m = sign(m, testID)
			m.Time = m.Time.Add(time.Hour)
			return m
		},
		"another key (a rotation)": func(m msgstore.Message) msgstore.Message { return sign(m, otherIdentity(t)) },
		"an import with the msg form": func(m msgstore.Message) msgstore.Message {
			m.Kind, m.Tier, m.To, m.Seq = "", "", nil, 0
			m = sign(m, testID)
			m.Imported = true
			return m
		},
		"an import with a tier": func(m msgstore.Message) msgstore.Message {
			m.Kind, m.To, m.Imported, m.Seq = "", nil, true, 0
			return sign(m, testID) // the tier is outside the import form
		},
		"an unsigned import": func(m msgstore.Message) msgstore.Message {
			m.Kind, m.Tier, m.To, m.Imported, m.Seq = "", "", nil, true, 0
			return m
		},
		"a msg with the import form": func(m msgstore.Message) msgstore.Message {
			m.Imported = true
			m = sign(m, testID)
			m.Imported = false
			return m
		},
	} {
		before := b.dropped.count(room)
		if _, ok := b.acceptMessage(room, spoil(good())); ok {
			t.Errorf("%s: accepted", name)
		}
		if b.dropped.count(room) != before+1 {
			t.Errorf("%s: not counted", name)
		}
	}
}
