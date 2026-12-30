package broker

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"time"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
)

// ConvertedRoom is what ConvertImportedRows did, or would do, in one room.
type ConvertedRoom struct {
	ID string
	// Agent and Login are the room's two parties.
	Agent, Login string
	// Rows is how many imported rows are now ordinary messages. Left is how
	// many stay as they were: rows that do not verify, so nobody sees them.
	Rows, Left int
}

// ConvertReport is what ConvertImportedRows did.
type ConvertReport struct {
	Rooms []ConvertedRoom
	// Unreadable is the rooms passed over: "<id>: <why>".
	Unreadable []string
}

// convertRoom is a room whose every shown imported row can be converted.
type convertRoom struct {
	ConvertedRoom
	rec *identity.Record
}

// ConvertImportedRows writes the imported 1.x rows of every room in the
// chat store as ordinary messages of this instance: the same id, sender,
// time, text and number, signed again in the message form. contact says
// whether a login is a contact now; its messages get that tier, so an agent
// that may not read a contact's text may not read these. An operator's get
// none.
//
// Every room is checked before anything is written. A row that a retired
// key signed refuses the whole run: its time lies in that key's span, so
// the key in use cannot sign it. A row that does not verify now is left as
// it is, since nobody sees it. A room whose record cannot be read is passed
// over and named. The store's files are copied to backup, which exists and is empty.
func ConvertImportedRows(recordsDir string, store *msgstore.Store, backup string, me *identity.Identity, retired identity.RetiredKeys, contact func(login string) bool, now time.Time) (out ConvertReport, err error) {
	t := identity.Trust{Self: me.ID(), SelfKey: me.PublicKey()}
	for _, k := range retired.Keys {
		if !bytes.Equal(k.Key, t.SelfKey) {
			t.Retired.Keys = append(t.Retired.Keys, k)
		}
	}
	recs := &roomRecords{own: filepath.Join(recordsDir, roomRecordsOwn)}
	own, err := recs.ownIDs(t.Self)
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	var todo []convertRoom
	for _, id := range own {
		rec, err := recs.ownRecord(t, id)
		if err != nil {
			out.Unreadable = append(out.Unreadable, id+": "+err.Error())
			continue
		}
		if rec == nil || rec.Deleted {
			continue
		}
		r, err := checkConvert(store, t, rec, now)
		if err != nil {
			return out, err
		}
		if r.Rows > 0 {
			todo = append(todo, r)
		} else if r.Left > 0 {
			out.Rooms = append(out.Rooms, r.ConvertedRoom)
		}
	}
	for _, r := range todo {
		readers := []string{
			ids.Party{Kind: ids.KindAgent, Instance: t.Self, Name: r.Agent}.String(),
			ids.Party{Kind: ids.KindUser, Instance: t.Self, Name: r.Login}.String(),
		}
		n, err := store.ConvertImported(r.ID, backup, readers, func(m msgstore.Message) (msgstore.Message, bool, error) {
			if !verifyMessage(r.rec, t, m, now).shown() {
				return m, false, nil
			}
			return convertRow(m, r.rec, t, me, contact, now)
		})
		if err != nil {
			return out, fmt.Errorf("chat records: %s: %w", r.ID, err)
		}
		r.Rows = n
		out.Rooms = append(out.Rooms, r.ConvertedRoom)
	}
	return out, nil
}

// checkConvert reads every imported row of rec's room and refuses one that
// cannot be converted.
func checkConvert(store *msgstore.Store, t identity.Trust, rec *identity.Record, now time.Time) (convertRoom, error) {
	r := convertRoom{ConvertedRoom: ConvertedRoom{ID: rec.ID}, rec: rec}
	if has, err := store.HasRoom(rec.ID); err != nil || !has {
		return r, err
	}
	for before := uint64(0); ; {
		page, more, err := store.Page(rec.ID, before, 0, 200)
		if err != nil {
			return r, err
		}
		for _, m := range page {
			if !m.Imported {
				continue
			}
			if !verifyMessage(rec, t, m, now).shown() {
				r.Left++
				continue
			}
			if key, _ := rec.SenderClass(t, t.Self, m.Time); !bytes.Equal(key, t.SelfKey) {
				return r, fmt.Errorf("chat records: %s: this instance's key was rotated after the import, so the imported messages cannot be signed again; nothing was changed", rec.ID)
			}
			r.Rows++
		}
		if !more || len(page) == 0 {
			break
		}
		before = page[0].Seq
	}
	if r.Rows == 0 {
		return r, nil
	}
	// Rows are imported only into a room of one agent and one login.
	e, ok := rec.Entry(t.Self)
	if !ok || len(e.Agents) == 0 || len(e.People) == 0 {
		return r, fmt.Errorf("chat records: %s: imported messages in a room that is not one agent's with one person; nothing was changed", rec.ID)
	}
	r.Agent, r.Login = e.Agents[0].Name, e.People[0].Name
	return r, nil
}

// convertRow is m as an ordinary message, checked as a reader checks it.
func convertRow(m msgstore.Message, rec *identity.Record, t identity.Trust, me *identity.Identity, contact func(string) bool, now time.Time) (msgstore.Message, bool, error) {
	m.Imported, m.Kind = false, msgstore.KindMsg
	if p, ok := ids.ParseParty(m.From); ok && p.Kind == ids.KindUser && contact(p.Name) {
		m.Tier = rooms.TierContact
	}
	m.Sig = me.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To,
		Kind: m.Kind, Tier: m.Tier, Time: m.Time, Text: m.Text, Files: m.Files})
	if v := verifyMessage(rec, t, m, now); !v.shown() {
		return m, false, fmt.Errorf("the message %s does not verify once converted (%s)", m.ID, v.Why)
	}
	return m, true, nil
}
