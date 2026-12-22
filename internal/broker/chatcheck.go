package broker

// The chat state as lever doctor reads it (design 5.2, rows chat rooms and
// chat messages): the own room records, the local chat server's copies of
// them, and the rows of the local store, read from disk while the broker
// and the chat server may run. It writes nothing.

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/stevegeek/lever/internal/fsutil"
	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
)

// serverRecordsDir is the records directory in a chat server's store
// (chatserver's recordsDir): <store>/records/<id>.json.
const serverRecordsDir = "records"

// ChatCheckInput is what CheckChatRecords reads.
type ChatCheckInput struct {
	// RecordsDir is the broker's records directory (state.ChatRecords).
	RecordsDir string
	// StoreDir is the local chat server's store (state.ChatStore); "" when
	// the instance has none.
	StoreDir string
	// BookDir is the room book (state.RoomBook): the rooms made on the
	// page, which have no record yet.
	BookDir string
	// Trust is the reader's: its id and key, retired keys, pin history.
	Trust identity.Trust
	Now   time.Time
	// Rows bounds the rows read per room, the newest; 0 reads none.
	Rows int
}

// ChatRecordsReport is what CheckChatRecords found.
type ChatRecordsReport struct {
	// Live counts the own standing records with an open agent span,
	// Retired those with none (config no longer wants them: their
	// operators still read them), Page the rooms made on the page that
	// have a record, Tombstones the deleted rooms.
	Live, Retired, Page, Tombstones int
	// Unreadable names each own record that does not read or verify,
	// with why.
	Unreadable []string
	// ServerAhead lists the own rooms whose record on the chat server is
	// newer than the local file or differs from it at its rev, or that
	// the server holds with no local file (design 4.1).
	ServerAhead []string
	// NotOnServer counts local records the server lacks or holds at a
	// lower rev: the broker's repair puts them.
	NotOnServer int
	// Rows counts the rows read in the rooms with a record, by class
	// (identity.Class); Imported counts the imported rows among the past.
	Rows     map[identity.Class]int
	Imported int
	// Orphans counts the rooms of the store that have rows and no record
	// here, and are not rooms made on the page.
	Orphans int
	// Known is the room ids of this instance the report knows: own
	// records, live or not, and rooms made on the page.
	Known map[string]bool
	// StoreError is why the store's rows could not be read; "" when they
	// were.
	StoreError string
}

// CheckChatRecords reads the chat state for doctor. An error is a records
// directory that could not be listed.
func CheckChatRecords(in ChatCheckInput) (ChatRecordsReport, error) {
	out := ChatRecordsReport{Rows: map[identity.Class]int{}, Known: map[string]bool{}}
	t := in.Trust
	recs := &roomRecords{own: filepath.Join(in.RecordsDir, roomRecordsOwn)}
	ownIDs, err := recs.ownIDs(t.Self)
	if errors.Is(err, fs.ErrNotExist) {
		ownIDs, err = nil, nil
	}
	if err != nil {
		return out, err
	}
	own := map[string]*identity.Record{}
	for _, id := range ownIDs {
		out.Known[id] = true
		r, err := recs.ownRecord(t, id)
		if err != nil || r == nil {
			why := "gone while read"
			if err != nil {
				why = err.Error()
			}
			out.Unreadable = append(out.Unreadable, id+": "+why)
			continue
		}
		own[id] = r
		switch {
		case r.Deleted:
			out.Tombstones++
		case !standingRecordOf(r):
			out.Page++
		case openAgent(r, t.Self):
			out.Live++
		default:
			out.Retired++
		}
	}
	for _, id := range pageRoomIDs(in.BookDir, t.Self) {
		out.Known[id] = true
	}
	if in.StoreDir == "" {
		return out, nil
	}
	if _, err := os.Lstat(in.StoreDir); errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	out.compareServer(in.StoreDir, t.Self, own)
	out.readRows(in, own)
	return out, nil
}

// openAgent reports whether self's entry in r has an open agent span.
func openAgent(r *identity.Record, self string) bool {
	m, ok := r.Entry(self)
	return ok && slices.ContainsFunc(m.Agents, func(p identity.PartySpan) bool { return p.Open() })
}

// pageRoomIDs is the ids of the rooms made on the page that the room book
// in dir holds; none when it does not read.
func pageRoomIDs(dir, self string) []string {
	if dir == "" || checkPrivate(dir, true) != nil {
		return nil
	}
	p := filepath.Join(dir, bookFileName)
	if checkPrivate(p, false) != nil {
		return nil
	}
	rs, _, _, err := readBook(p)
	if err != nil {
		return nil
	}
	var out []string
	for _, r := range rs {
		if id := ids.Room(self, r.Key); id != "" {
			out = append(out, id)
		}
	}
	return out
}

// compareServer compares each own record with the chat server's copy.
func (out *ChatRecordsReport) compareServer(store, self string, own map[string]*identity.Record) {
	dir := filepath.Join(store, serverRecordsDir)
	srv := map[string]*identity.Record{}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if owner, valid := ids.RoomOwner(id); !ok || !valid || owner != self || !e.Type().IsRegular() {
			continue
		}
		b, err := fsutil.ReadRegularFile(filepath.Join(dir, e.Name()), identity.MaxRecordBytes)
		if err != nil {
			continue
		}
		if r, err := identity.ParseRecord(b); err == nil && r.ID == id {
			srv[id] = r
		}
	}
	for _, id := range slices.Sorted(maps.Keys(srv)) {
		if _, ok := own[id]; !ok && !out.Known[id] {
			out.ServerAhead = append(out.ServerAhead, fmt.Sprintf("%s: on the chat server (rev %d) with no local record", id, srv[id].Rev))
		}
	}
	for _, id := range slices.Sorted(maps.Keys(own)) {
		l, s := own[id], srv[id]
		switch {
		case s == nil || s.Rev < l.Rev:
			out.NotOnServer++
		case s.Rev > l.Rev || s.DigestHex() != l.DigestHex():
			out.ServerAhead = append(out.ServerAhead, fmt.Sprintf("%s: rev %d here, %d on the chat server", id, l.Rev, s.Rev))
		}
	}
}

// readRows classes the newest rows of each room with a live record, and
// counts the store's rooms that have no record and are no page room.
func (out *ChatRecordsReport) readRows(in ChatCheckInput, own map[string]*identity.Record) {
	ents, err := os.ReadDir(in.StoreDir)
	if err != nil {
		out.StoreError = err.Error()
		return
	}
	known := map[string]bool{}
	for id := range out.Known {
		known[storeRoomDir(id)] = true
	}
	for _, e := range ents {
		if e.IsDir() && storeRoomDirName(e.Name()) && !known[e.Name()] {
			out.Orphans++
		}
	}
	if in.Rows <= 0 {
		return
	}
	st, err := msgstore.Open(in.StoreDir)
	if err != nil {
		out.StoreError = err.Error()
		return
	}
	for _, id := range slices.Sorted(maps.Keys(own)) {
		rec := own[id]
		if rec.Deleted {
			continue
		}
		if has, err := st.HasRoom(id); err != nil || !has {
			continue
		}
		msgs, err := newestRows(st, id, in.Rows)
		if err != nil {
			out.StoreError = err.Error()
			continue
		}
		for _, m := range msgs {
			v := verifyMessage(rec, in.Trust, m, in.Now)
			out.Rows[v.Class]++
			if v.Imported {
				out.Imported++
			}
		}
	}
}

// newestRows is at most n of the newest rows of room.
func newestRows(st *msgstore.Store, room string, n int) ([]msgstore.Message, error) {
	var out []msgstore.Message
	before := uint64(0)
	for len(out) < n {
		page, more, err := st.Page(room, before, 0, min(n-len(out), 200))
		if err != nil {
			return out, err
		}
		out = append(out, page...)
		if !more || len(page) == 0 {
			break
		}
		before = page[0].Seq
	}
	return out, nil
}

// storeRoomDir is the directory name msgstore keeps room in: the first 32
// hex digits of the SHA-256 of its id (msgstore's roomDir).
func storeRoomDir(room string) string {
	h := sha256.Sum256([]byte(room))
	return hex.EncodeToString(h[:])[:32]
}

func storeRoomDirName(name string) bool {
	if len(name) != 32 {
		return false
	}
	_, err := hex.DecodeString(name)
	return err == nil && strings.ToLower(name) == name
}
