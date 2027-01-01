package chatserver

import (
	"fmt"
	"math"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/msgstore"
)

// long is a message of by of the most characters, each six bytes in JSON:
// about 96 KiB in the store.
func (f *rfix) long(by *identity.Identity, from string) msgstore.Message {
	m := f.msg(by, f.room, from, nil, nil)
	m.Text = strings.Repeat("<", msgstore.MaxText)
	m.Sig = by.SignMessage(identity.MessageFields{ID: m.ID, Room: m.Room, From: m.From, To: m.To, Kind: m.Kind,
		Tier: m.Tier, Time: m.Time, Text: m.Text})
	return m
}

// TestMembersCannotRotateHistory: members that spend a whole hour's bytes
// in a room, alone and then together, push out only their own rows: the
// owner's and a quiet member's are all still read.
func TestMembersCannotRotateHistory(t *testing.T) {
	f := newRFix(t, nil)
	f.mustPut(f.o, sign(t, f.o, f.room, 1, rt0, rt0, ent(f.o, rt0, time.Time{}, "alpha"), ent(f.m, rt0, time.Time{}, "beta"),
		ent(f.l, rt0, time.Time{}, "delta"), ent(f.p, rt0, time.Time{}, "gamma")))
	for range 5 {
		f.mustPost(f.o, f.msg(f.o, f.room, agentP(f.o, "alpha"), nil, nil))
		f.mustPost(f.p, f.msg(f.p, f.room, agentP(f.p, "gamma"), nil, nil))
	}
	kept := func() (n int) {
		t.Helper()
		st := f.s.tenant(f.o.ID()).store
		for before := uint64(0); ; {
			ms, more, err := st.Page(f.room, before, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range ms {
				if p, _ := ids.ParseParty(m.From); p.Instance == f.o.ID() || p.Instance == f.p.ID() {
					n++
				}
			}
			if !more {
				return n
			}
			before = ms[0].Seq
		}
	}
	flood := func(by *identity.Identity, from string) bool {
		a := f.post(by, f.long(by, from))
		if a.code != 200 && a.word() != WordQuota {
			t.Fatalf("the flood = %d %s", a.code, a.body)
		}
		return a.code == 200
	}
	n := 0
	for flood(f.m, agentP(f.m, "beta")) {
		n++
	}
	if int64(n)*96_000 < 12<<20 {
		t.Fatalf("a flood of %d rows; the test needs more than the room keeps", n)
	}
	if got := kept(); got != 10 {
		t.Fatalf("after one member's flood %d of the others' 10 rows are left", got)
	}
	f.clock = f.clock.Add(61 * time.Minute)
	for a, b := true, true; a || b; {
		a = flood(f.m, agentP(f.m, "beta"))
		b = flood(f.l, agentP(f.l, "delta"))
	}
	if got := kept(); got != 10 {
		t.Fatalf("after two members' flood %d of the others' 10 rows are left", got)
	}
}

// TestLimitMemory: a hub's child sets its memory limit, and leaves one the
// environment set.
func TestLimitMemory(t *testing.T) {
	old := debug.SetMemoryLimit(math.MaxInt64)
	t.Cleanup(func() { debug.SetMemoryLimit(old) })
	limitMemory()
	if got := debug.SetMemoryLimit(-1); got != hubMemory {
		t.Fatalf("the limit is %d", got)
	}
	debug.SetMemoryLimit(1 << 30)
	limitMemory()
	if got := debug.SetMemoryLimit(-1); got != 1<<30 {
		t.Fatalf("a limit already set became %d", got)
	}
}

// TestTwoBusyRoomsStayCached: two full rooms of one owner are both held in
// memory while each is read in turn, within the hub's bound.
func TestTwoBusyRoomsStayCached(t *testing.T) {
	f := newRFix(t, nil)
	st := f.s.tenant(f.o.ID()).store
	var rooms []string
	for i := range 2 {
		id := ids.Room(f.o.ID(), ids.NamedSlot(fmt.Sprintf("busy%d", i)))
		rooms = append(rooms, id)
		f.mustPut(f.o, sign(t, f.o, id, 1, rt0, rt0, ent(f.o, rt0, time.Time{}, "alpha")))
		// The owner's rows of 2 KiB, about 7 MiB: into the second file.
		for range 7 << 20 / 2400 {
			f.seq++
			if _, err := st.Post(msgstore.Message{ID: msgID(f.o.ID(), f.seq), Room: id, From: agentP(f.o, "alpha"),
				Kind: msgstore.KindMsg, Text: strings.Repeat("a", 2048), Time: rt0, Sig: "c2ln"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	for range 2 {
		for _, id := range rooms {
			if a := do(t, f.s, who(f.o), "GET", postPath(id), nil); a.code != 200 {
				t.Fatalf("history = %d %s", a.code, a.body)
			}
			if n, held := f.s.cache.Held(); n != 2 || held > hubCache {
				t.Fatalf("%d rooms held, %d bytes", n, held)
			}
		}
	}
}
