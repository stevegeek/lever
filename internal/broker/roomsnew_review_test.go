package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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

// S2: the cache never goes back to a lower rev. A repair that read rev N
// and puts it while a post writes N+1 is refused by the server; the cache
// then holds N+1 (the file), never N.
func TestRecordRoomsRepairRacesAWrite(t *testing.T) {
	f := newRecFixture(t)
	f.halt()
	key := rooms.DM("scratch", opLogin)
	if rec := f.post(t, opLogin, key, "hello", "k1"); rec.Code != http.StatusCreated {
		t.Fatalf("post = %d %s", rec.Code, rec.Body)
	}
	r, id := f.b.recRooms, f.id(key)
	n := f.localRecord(t, key)
	// The cache keeps the higher rev whatever order the notes come in.
	higher := cloneRecord(n)
	higher.Rev++
	r.wrote(&higher)
	r.wrote(n)
	if got, _ := r.record(id); got.Rev != n.Rev+1 {
		t.Fatalf("the cache went back to rev %d", got.Rev)
	}
	r.forget(id)
	// The server lost the record: the repair puts N, and a write of N+1
	// lands (here and on the server) just before that put.
	f.recs.mu.Lock()
	delete(f.recs.recs, id)
	var once sync.Once
	f.recs.onPut = func([]byte) {
		once.Do(func() {
			next, raw, err := r.rs.records.signOwn(r.write(serverRec{Known: true}), cloneRecord(n))
			if err != nil {
				t.Error(err)
				return
			}
			r.wrote(next)
			f.recs.mu.Lock()
			f.recs.recs[id] = raw
			f.recs.mu.Unlock()
		})
	}
	f.recs.mu.Unlock()
	failed := r.repair(context.Background(), map[string]serverRec{})
	if len(failed) != 1 || !errors.Is(failed[0].Err, errNotPut) {
		t.Fatalf("failed = %v", failed)
	}
	if got, err := r.record(id); err != nil || got.Rev != n.Rev+1 {
		t.Fatalf("after the race the cache holds %+v %v, want rev %d", got, err, n.Rev+1)
	}
	if r.serverOf(id).Known {
		t.Fatal("a refused put left the server's state as known")
	}
}

// aheadServer puts on f's record routes a record of id at rev+5, signed by
// the owner: a server ahead of the local file (a restored state directory).
func aheadServer(t *testing.T, f *recFixture, local *identity.Record) uint64 {
	t.Helper()
	ahead := cloneRecord(local)
	ahead.Rev, ahead.Time = local.Rev+5, local.Time.Add(time.Second)
	raw, err := testID.SignRoom(ahead)
	if err != nil {
		t.Fatal(err)
	}
	f.recs.mu.Lock()
	f.recs.recs[local.ID] = raw
	f.recs.mu.Unlock()
	return ahead.Rev
}

// S3: a server ahead of the local file is never signed above without the
// operator's choice. After a restart (nothing known of the server), a post
// asks it, is refused with errServerAhead, and the local file does not
// move; FailedRooms shows the room. A spawn whose room's record must change
// is refused: no exemption for a server ahead.
func TestRecordRoomsServerAheadFailsClosed(t *testing.T) {
	dir, recs, chat := filepath.Join(t.TempDir(), "recs"), newFakeRecs(), newFakeChat(t)
	team := withNamed(rooms.Named{Name: "team", Members: []string{"assistant", "worker"}, People: []string{opLogin}})
	f := recBroker(t, dir, recs, chat, team)
	f.halt()
	key := rooms.NamedRoom("team")
	if rec := f.post(t, opLogin, key, "hello", "k1"); rec.Code != http.StatusCreated {
		t.Fatalf("post = %d %s", rec.Code, rec.Body)
	}
	local := f.localRecord(t, key)
	aheadServer(t, f, local)

	// A restart with the room's members changed: the post must not sign
	// above the server.
	g := recBroker(t, dir, recs, chat, withNamed(rooms.Named{Name: "team", Members: []string{"assistant", "worker", "scratch"}, People: []string{opLogin}}))
	g.halt()
	g.b.recRooms.mu.Lock()
	clear(g.b.recRooms.failed) // as a start before any pass ran
	clear(g.b.recRooms.synced)
	g.b.recRooms.mu.Unlock()
	if rec := g.post(t, opLogin, key, "again", "k2"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("post = %d %s", rec.Code, rec.Body)
	}
	if got := g.localRecord(t, key); got.Rev != local.Rev {
		t.Fatalf("the local file moved to rev %d above a server that is ahead", got.Rev)
	}
	err := g.b.recRooms.ensure(context.Background(), key)
	var ahead *serverAheadError
	if !errors.As(err, &ahead) || ahead.Local != local.Rev {
		t.Fatalf("ensure = %v", err)
	}
	fr := g.b.FailedRooms()
	if len(fr) != 1 || fr[0].ID != f.id(key) || fr[0].Room != key || !strings.Contains(fr[0].Error, "newer or different") {
		t.Fatalf("FailedRooms = %+v", fr)
	}
	// A spawn of an agent of the room: its record cannot take the agent.
	if err := g.b.roomsAfterSpawn(context.Background(), "scratch"); err == nil || !strings.Contains(err.Error(), f.id(key)) {
		t.Fatalf("roomsAfterSpawn = %v", err)
	}
	if got := g.localRecord(t, key); got.Rev != local.Rev {
		t.Fatal("the spawn's reconcile signed above the server")
	}
}

// S8: after a restart nothing is known of the server: a record the server
// lacks (a crash between the file and the PUT) is put at the first post,
// with no repair first.
func TestRecordRoomsRestartPutsAnUnsentRecord(t *testing.T) {
	dir, recs, chat := filepath.Join(t.TempDir(), "recs"), newFakeRecs(), newFakeChat(t)
	key := rooms.DM("scratch", opLogin)
	f := recBroker(t, dir, recs, chat)
	f.halt()
	if rec := f.post(t, opLogin, key, "hello", "k1"); rec.Code != http.StatusCreated {
		t.Fatalf("post = %d %s", rec.Code, rec.Body)
	}
	id := f.id(key)
	recs.mu.Lock()
	delete(recs.recs, id)
	recs.mu.Unlock()
	g := recBroker(t, dir, recs, chat)
	g.halt()
	g.b.recRooms.mu.Lock()
	clear(g.b.recRooms.synced) // as a start whose first repair has not run
	g.b.recRooms.mu.Unlock()
	if rec := g.post(t, opLogin, key, "after the restart", "k2"); rec.Code != http.StatusCreated {
		t.Fatalf("post = %d %s", rec.Code, rec.Body)
	}
	if got := recs.get(t, id); got == nil || got.Rev != g.localRecord(t, key).Rev {
		t.Fatal("the record the server lacked was not put before the post")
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

// S5, S7: a reconcile that failed is shown (FailedRooms, doctor's view)
// and tried again by the records loop with no other change: a retiring
// room whose file did not read is retired once it reads again, which a
// repair alone would not do.
func TestRecordRoomsLoopRetriesFailures(t *testing.T) {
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
	p := f.b.recRooms.rs.records.path(id)
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	// A broker on a config without the room: its start reconcile cannot
	// read the room's file, so the retire fails.
	g := recBroker(t, dir, recs, chat)
	g.halt()
	fr := g.b.FailedRooms()
	if len(fr) == 0 || !slices.ContainsFunc(fr, func(x RecordFailure) bool { return x.ID == id && x.Room == "" }) {
		t.Fatalf("FailedRooms = %+v", fr)
	}
	rec := callOperator(t, g.b, http.MethodGet, PathOperatorChatDropped, "")
	var out ChatDroppedResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || !slices.ContainsFunc(out.RecordFailures, func(x RecordFailure) bool { return x.ID == id }) {
		t.Fatalf("doctor's view %d %s", rec.Code, rec.Body)
	}
	// Its loop again, fast; the file is mended while it runs. Nothing else
	// changes: only the loop's retry of the failed reconcile retires it.
	g.b.recordEvery, g.b.recordRetry = 5*time.Millisecond, 5*time.Millisecond
	g.b.recStop = make(chan struct{})
	g.b.recJob.Add(1)
	go g.b.runRecords()
	t.Cleanup(func() {
		close(g.b.recStop)
		g.b.recJob.Wait()
	})
	time.Sleep(30 * time.Millisecond)
	if err := os.Chmod(p, 0o600); err != nil {
		t.Fatal(err)
	}
	worker := ids.Party{Kind: ids.KindAgent, Instance: testID.ID(), Name: "worker"}
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		r, err := g.b.recRooms.rs.records.ownRecord(g.b.recRooms.trust, id)
		if err == nil && r != nil && !r.PartyOpen(worker) && len(g.b.FailedRooms()) == 0 {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("the failed retire was not tried again: %+v %v, failed %+v", r, err, g.b.FailedRooms())
		}
	}
}
