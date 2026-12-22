package broker

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/msgstore"
	"github.com/stevegeek/lever/internal/rooms"
	"github.com/stevegeek/lever/internal/wire"
)

// S1: a room that leaves the standing set keeps being checked against its
// record: a row before its cut is refused, though acceptOld (the check by
// the current key alone) takes it. An own id with no record that is not a
// page room's has no row at all.
func TestRecordRoomsRowsOfARoomThatLeftTheSet(t *testing.T) {
	dir, recs, chat := filepath.Join(t.TempDir(), "recs"), newFakeRecs(), newFakeChat(t)
	team := withNamed(rooms.Named{Name: "team", Members: []string{"assistant", "worker"}, People: []string{opLogin}})
	f := recBroker(t, dir, recs, chat, team)
	f.halt()
	key := rooms.NamedRoom("team")
	id := f.id(key)
	if out := chatSendAs(t, f.b, "worker", id, "first"); !out.OK {
		t.Fatalf("send %+v", out)
	}
	settle(f.b)
	rec := f.localRecord(t, key)
	// The room leaves the set (config no longer has it).
	g := recBroker(t, dir, recs, chat)
	g.halt()
	if s := g.b.recRooms.set(); s == nil {
		t.Fatal("no set")
	} else if _, ok := s.Room(id); ok {
		t.Fatal("the room is still standing")
	}
	worker := ids.Party{Kind: ids.KindAgent, Instance: testID.ID(), Name: "worker"}
	early := signedRow(t, testID, id, worker, msgstore.KindMsg, "", rec.Cut.Add(-time.Minute).UTC())
	if _, ok := g.b.acceptOld(id, early); !ok {
		t.Fatal("the test row does not pass the old check: it proves nothing")
	}
	if _, _, ok := g.b.acceptRow(id, early); ok {
		t.Fatal("a row before the record's cut passed in a room that left the set")
	}
	// The real row still reads, for the operator.
	stored := chat.all(t, id)
	if len(stored) != 1 {
		t.Fatalf("stored %+v", stored)
	}
	if _, _, ok := g.b.acceptRow(id, stored[0]); !ok {
		t.Fatal("the room's own row no longer passes")
	}
	// An own id with no record (an alpha.6 id) has no row, and is read
	// without the server.
	old := ids.Room(testID.ID(), rooms.DM("scratch", opLogin))
	row := signedRow(t, testID, old, worker, msgstore.KindMsg, "", time.Now().UTC())
	if _, ok := g.b.acceptOld(old, row); !ok {
		t.Fatal("the test row does not pass the old check")
	}
	if _, _, ok := g.b.acceptRow(old, row); ok || !g.b.recRooms.noRecord(old) {
		t.Fatal("a row of an own id with no record passed")
	}
}

// Page rooms have no records until W8: with the standing rooms on records
// their rows are still read (acceptOld), and they are candidates of
// Between and Peers after the standing rooms, as in the table.
func TestRecordRoomsPageRooms(t *testing.T) {
	f := recBroker(t, filepath.Join(t.TempDir(), "recs"), newFakeRecs(), nil, bookOpts(filepath.Join(t.TempDir(), "rooms"))...)
	pr := f.create(t, opLogin, "pair", []string{"scratch", "worker"}, nil, true)
	key := id2key(f, pr.ID)
	if !strings.HasPrefix(key, "page:") || f.b.recRooms.onRecords(pr.ID) {
		t.Fatalf("page room %+v key %q", pr, key)
	}
	if rec := f.post(t, opLogin, key, "@scratch in the page room", "k1"); rec.Code != http.StatusCreated {
		t.Fatalf("post = %d %s", rec.Code, rec.Body)
	}
	settle(f.b)
	if h, code := f.history(t, opLogin, key); code != http.StatusOK || len(h.Messages) != 2 || h.Messages[1].Text != "@scratch in the page room" {
		t.Fatalf("history = %d %+v", code, h)
	}
	ah, _ := historyAs(t, f.b, "scratch", wire.ChatHistoryRequest{Room: pr.ID})
	if got := texts(ah); !slices.Contains(got, "@scratch in the page room") {
		t.Fatalf("chat_history = %v", got)
	}
	// The room questions, page room included, are the table's.
	tbl, err := rooms.New(f.b.roomsCfg, spawnedRegistry{f.b}, f.b.book, nil)
	if err != nil {
		t.Fatal(err)
	}
	parties := []rooms.Party{rooms.Agent("assistant"), rooms.Agent("scratch"), rooms.Agent("worker"),
		rooms.User(opLogin), rooms.User(op2Login), rooms.User(contactLogin)}
	keys := append(tbl.AllRooms(), "page:00")
	want, got := recordQuestions(tbl, parties, keys), recordQuestions(f.b.recRooms, parties, keys)
	if !slices.Equal(want, got) {
		for i := range min(len(want), len(got)) {
			if want[i] != got[i] {
				t.Errorf("got  %s\nwant %s", got[i], want[i])
			}
		}
		t.Fatalf("%d answers, want %d", len(got), len(want))
	}
	if r, err := f.b.recRooms.Between(rooms.Agent("scratch"), rooms.Agent("worker")); err != nil || r == "" {
		t.Fatalf("between = %q %v", r, err)
	}
}

// S4: a config the table takes and the standing rooms refuse stops the
// start (CheckStandingRooms), and a broker given one anyway says why it has
// no rooms in doctor's view.
func TestRecordRoomsConfigStandingRefuses(t *testing.T) {
	var workers, members []string
	for i := range rooms.MaxRoomParties {
		w := fmt.Sprintf("w%d", i)
		workers, members = append(workers, w), append(members, w)
	}
	big := rooms.Config{Manager: "assistant", Workers: workers, Operators: []string{opLogin},
		Named: []rooms.Named{{Name: "all", Members: append(members, "assistant")}}}
	if _, err := rooms.New(big, nil, nil, nil); err != nil {
		t.Fatalf("the table refuses the config too: %v", err)
	}
	if err := CheckStandingRooms(big); err == nil || !strings.Contains(err.Error(), "at most") {
		t.Fatalf("CheckStandingRooms = %v", err)
	}
	shared := rooms.Config{Manager: "assistant", Operators: []string{opLogin}, Named: []rooms.Named{{Name: "s", Shared: &rooms.Shared{}}}}
	if err := CheckStandingRooms(shared); err == nil {
		t.Fatal("a shared room passed")
	}
	if err := CheckStandingRooms(rooms.Config{Manager: "assistant", Workers: []string{"worker"}, Operators: []string{opLogin}}); err != nil {
		t.Fatal(err)
	}
	f := chatBroker(t, withRecords(filepath.Join(t.TempDir(), "recs"), newFakeRecs(), identity.RetiredKeys{}), func(c *Config) {
		c.Dispatch.Rooms.Workers = append(c.Dispatch.Rooms.Workers, workers...)
		c.Dispatch.Rooms.Named = []rooms.Named{{Name: "all", Members: append(slices.Clone(members), "assistant")}}
	})
	if f.b.rooms != nil || f.b.recRooms != nil {
		t.Fatal("the broker built rooms the standing set refuses")
	}
	rec := callOperator(t, f.b, http.MethodGet, PathOperatorChatDropped, "")
	var out ChatDroppedResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || !strings.Contains(out.RoomsOff, "at most") {
		t.Fatalf("doctor's view %d %s", rec.Code, rec.Body)
	}
}
