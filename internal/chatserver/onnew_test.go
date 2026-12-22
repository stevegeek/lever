package chatserver

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/identity"
	"github.com/stevegeek/lever/internal/ids"
)

// TestOnNew (gate A S8): the matrix, records, bounds and quota tests again
// on the production constructor, as a child builds it: New, central, with
// records required, every request over a real TLS connection with the
// caller's own key (the hub on the Unix socket, a served instance on TCP),
// not an injected caller on the compat Listen.
func TestOnNew(t *testing.T) {
	rfixOnNew = true
	t.Cleanup(func() { rfixOnNew = false })
	for _, c := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"Matrix", TestMatrix},
		{"RecordsRequiredNoRecord", TestRecordsRequiredNoRecord},
		{"RecordsRequiredRemovedRoutes", TestRecordsRequiredRemovedRoutes},
		{"NoDeleteRoute", TestNoDeleteRoute},
		{"PastMemberGetsClosingRecord", TestPastMemberGetsClosingRecord},
		{"PutChecks", TestPutChecks},
		{"BackdatedSpanRefused", TestBackdatedSpanRefused},
		{"SystemRow", TestSystemRow},
		{"PostChecks", TestPostChecks},
		{"ImportedRows", TestImportedRows},
		{"TombstoneAndReopen", TestTombstoneAndReopen},
		{"RaisedCut", TestRaisedCut},
		{"RoomListPages", TestRoomListPages},
		{"RecordRacesPost", TestRecordRacesPost},
		{"DatedBackAfterSpanClosed", TestDatedBackAfterSpanClosed},
		{"SpanNotReopened", TestSpanNotReopened},
		{"PastWriteFailsClosed", TestPastWriteFailsClosed},
		{"TombstoneServedToPastMembers", TestTombstoneServedToPastMembers},
		{"RestartDropsTombstoneRows", TestRestartDropsTombstoneRows},
		{"UnservedInstanceInRecord", TestUnservedInstanceInRecord},
		{"RecordRacesPostUnderLock", TestRecordRacesPostUnderLock},
		{"GuestMarksCounted", TestGuestMarksCounted},
		{"GuestsCleanStop", TestGuestsCleanStop},
		{"GuestBoundsSmallStore", TestGuestBoundsSmallStore},
		{"GuestShare", TestGuestShare},
		{"GuestsTogether", TestGuestsTogether},
		{"GuestsKeptAndRebuilt", TestGuestsKeptAndRebuilt},
		{"GuestRescanAtBound", TestGuestRescanAtBound},
		{"TombstoneFlood", TestTombstoneFlood},
		{"RecordWriteRate", TestRecordWriteRate},
		{"RoomCapsUnderChurn", TestRoomCapsUnderChurn},
		{"Epochs", TestEpochs},
		{"TombstoneCrashKeepsBounds", TestTombstoneCrashKeepsBounds},
		{"GuestReadsBounded", TestGuestReadsBounded},
		{"RestartDropsRowsBeforeCut", TestRestartDropsRowsBeforeCut},
		{"ReplayBeforeBound", TestReplayBeforeBound},
	} {
		t.Run(c.name, c.run)
	}
}

// TestMatrixHub (gate A S8): the hub, the supervising instance of a
// central server, on its Unix socket, as an owner and as a member: it
// writes its own room's record and posts and reads in it, a member reads
// and posts there and cannot write it; in another owner's room it posts,
// reads and marks as a member and cannot write the record. Its status
// route answers on the socket only. A key no pin lists completes no
// request.
func TestMatrixHub(t *testing.T) {
	f := newRFixProd(t, nil)
	h, o, m, x := f.h, f.o, f.m, f.x
	ok := func(what string, a answer, code int) {
		t.Helper()
		if a.code != code {
			t.Fatalf("%s = %d %s, want %d", what, a.code, a.body, code)
		}
	}
	// Its own room.
	hr := ids.Room(h.ID(), ids.NamedSlot("hub"))
	he := ent(h, rt0, time.Time{}, "hubagent")
	rec := sign(t, h, hr, 1, rt0, rt0, he, ent(m, rt0, time.Time{}, "beta"))
	ok("hub put", do(t, f.s, who(h), "PUT", "/v1/rooms/"+hr, rec), 200)
	ok("member put in the hub's room", do(t, f.s, who(m), "PUT", "/v1/rooms/"+hr, rec), 403)
	f.clock = rt0.Add(time.Minute)
	ok("hub post", f.post(h, f.msg(h, hr, agentP(h, "hubagent"), nil, nil)), 200)
	ok("member post in the hub's room", f.post(m, f.msg(m, hr, agentP(m, "beta"), nil, nil)), 200)
	for _, by := range []*identity.Identity{h, m} {
		if got, a := f.history(by, hr); a.code != 200 || len(got) != 2 {
			t.Fatalf("history of the hub's room = %q %d %s", got, a.code, a.body)
		}
	}
	ok("stranger get of the hub's room", do(t, f.s, who(x), "GET", "/v1/rooms/"+hr, nil), 404)
	if l, a := f.list(m, h, ""); a.code != 200 || len(l.Rooms) != 1 {
		t.Fatalf("the member lists the hub's rooms: %d %s", a.code, a.body)
	}

	// A member of another owner's room.
	oe := ent(o, rt0, time.Time{}, "alpha")
	orec := sign(t, o, f.room, 1, f.clock, rt0, oe, ent(h, f.clock, time.Time{}, "hubagent"))
	f.mustPut(o, orec)
	f.clock = rt0.Add(2 * time.Minute)
	post := f.msg(h, f.room, agentP(h, "hubagent"), nil, nil)
	ok("hub post as a member", f.post(h, post), 200)
	if got, a := f.history(h, f.room); a.code != 200 || len(got) != 1 {
		t.Fatalf("the hub's history as a member = %q %d %s", got, a.code, a.body)
	}
	ok("hub read mark as a member", do(t, f.s, who(h), "POST", "/v1/rooms/"+f.room+"/marks",
		Mark{Kind: MarkRead, Reader: agentP(h, "hubagent"), Upto: post.ID}), 200)
	ok("hub put of another's room", do(t, f.s, who(h), "PUT", "/v1/rooms/"+f.room, orec), 403)
	sum := do(t, f.s, who(h), "POST", "/v1/summary", SummaryRequest{Reader: agentP(h, "hubagent"), Rooms: []string{f.room, hr}})
	var sa SummaryAnswer
	if sum.code != 200 || json.Unmarshal(sum.body, &sa) != nil || len(sa.Rooms) != 2 {
		t.Fatalf("the hub's summary = %d %s", sum.code, sum.body)
	}

	// Status: the hub on the socket; never over TCP.
	ok("hub status", do(t, f.s, who(h), "GET", "/v1/status", nil), 200)
	ok("owner status", do(t, f.s, who(o), "GET", "/v1/status", nil), 404)
	// An unpinned key: no handshake, no answer.
	stranger := newIdentity(t)
	ok("an unpinned key", do(t, f.s, who(stranger), "GET", "/v1/hello", nil), 0)
}
