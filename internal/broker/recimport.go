package broker

// The record of a direct room the 1.x importer fills (design 5.3, 2.4),
// written while no broker and no chat server run: the importer holds the
// chat server's lock and the identity lock.

import (
	"bytes"
	"errors"
	"fmt"
	"time"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
)

// ImportedRoom is the record of a direct room the importer writes rows
// into. Rows dated before Since are not imported: the room had a record
// before this import, and its cut never moves back.
type ImportedRoom struct {
	ID     string
	Since  time.Time
	Record *identity.Record
}

// ErrImportServerHolds: the chat server's store holds a record of the room
// and this directory has no local record of it (a restored state
// directory). Nothing is imported into that room.
var ErrImportServerHolds = errors.New("the chat store holds a record of this room that the local records do not")

// ImportDirectRecord returns the record of the direct room of agent and
// login (ids.DirectSlot), owned by me, in the records directory dir
// (state.ChatRecords), writing it first when there is none: cut, and the
// spans of this instance, its key, the agent and the login, all from
// oldest, the oldest row to import, so the imported rows verify (class
// past, imported) against it. Its rev is 1 and its time now. The broker
// puts it on the chat server at its next start (the repair) and its
// reconcile keeps those spans. serverHolds says the chat server's store
// already holds a record of the id: with no local record that refuses
// (ErrImportServerHolds). A room that already has a local record keeps
// it, unchanged: the importer then imports only rows from its cut on.
func ImportDirectRecord(dir string, me *identity.Identity, retired identity.RetiredKeys, serverHolds bool, agent, login string, oldest, now time.Time) (ImportedRoom, error) {
	slot := ids.DirectSlot(agent, login)
	id := ids.Room(me.ID(), slot)
	if slot == "" || id == "" {
		return ImportedRoom{}, fmt.Errorf("chat records: no direct room for %q and %q", agent, login)
	}
	recs, err := openRoomRecords(dir)
	if err != nil {
		return ImportedRoom{}, err
	}
	t := identity.Trust{Self: me.ID(), SelfKey: me.PublicKey()}
	for _, k := range retired.Keys {
		if !bytes.Equal(k.Key, t.SelfKey) {
			t.Retired.Keys = append(t.Retired.Keys, k)
		}
	}
	prev, err := recs.ownRecord(t, id)
	if err != nil {
		return ImportedRoom{}, err
	}
	if prev != nil {
		if prev.Deleted {
			return ImportedRoom{}, fmt.Errorf("chat records: %s was deleted; nothing is imported into it", id)
		}
		return ImportedRoom{ID: id, Since: prev.Cut, Record: prev}, nil
	}
	if serverHolds {
		return ImportedRoom{}, ErrImportServerHolds
	}
	oldest = signedNow(oldest)
	if oldest.After(now) {
		return ImportedRoom{}, fmt.Errorf("chat records: %s: an imported row is dated after now", id)
	}
	want := newPartyWant()
	want.agents[agent] = true
	want.people[login] = true
	next, _, _ := nextRecord(nil, id, map[string]*partyWant{t.Self: want}, t, oldest)
	rec, _, err := recs.signOwn(ownWrite{Me: me, Trust: t, Server: serverRec{Known: true}, ImportCut: oldest, Now: now}, next)
	if err != nil {
		return ImportedRoom{}, err
	}
	return ImportedRoom{ID: id, Since: rec.Cut, Record: rec}, nil
}
