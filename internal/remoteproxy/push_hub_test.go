package remoteproxy

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// asHub makes a push test's config a hub's: no manager, no agent source.
func asHub(cfg *Config) {
	cfg.Hub, cfg.ChatAgent, cfg.Spawned = "hub", "", nil
	cfg.Operators = cfg.AllowedUsers
}

// ownerRoom is room n of another owner o.
func ownerRoom(o, n int) string {
	return fmt.Sprintf("%08x-8b4d-4a2f-9c3e-1d2b3c4d5e6f.r%032x", o, n)
}

func ownerID(o int) string { return ownerRoom(o, 0)[:36] }

// list adds rooms to the operator's room list.
func (e *triggerEnv) list(ids ...string) {
	rs, _ := e.chat.Rooms(context.Background(), chatOp)
	for _, id := range ids {
		rs = append(rs, dmRoom(id, "w1", "op", chatOp))
	}
	e.chat.setRooms(chatOp, rs)
}

// TestHubPushRoutes: a hub with push serves the worker, the key and the
// subscriptions, and its page's policy admits the worker; without push each
// is a 404. The agent, file and voice routes stay 404 either way.
func TestHubPushRoutes(t *testing.T) {
	for _, on := range []bool{true, false} {
		cfg := hubConfig(t)
		fs := &fakeSender{}
		pcfg, p := pushConfig(t, newPageHub(t), fs, nil)
		cfg.AllowedUsers, cfg.Operators = pcfg.AllowedUsers, pcfg.AllowedUsers
		if on {
			cfg.Push = p
		}
		h := newTestHandler(cfg)
		want := func(ok int) int {
			if on {
				return ok
			}
			return http.StatusNotFound
		}
		for path, code := range map[string]int{chatSWPath: want(200), pushKeyPath: want(200),
			"/lever/api/agents/w1/info": 404, "/lever/api/files/w1": 404, "/lever/api/templates": 404} {
			if rw := chatDo(h, chatOp, "GET", path); rw.Code != code {
				t.Errorf("push %v: GET %s: %d, want %d", on, path, rw.Code, code)
			}
		}
		if rw := pushWrite(h, chatOp, "POST", subBody("op1")); rw.Code != want(201) {
			t.Errorf("push %v: subscribe: %d %s", on, rw.Code, rw.Body)
		}
		if on && len(p.store.Subs(chatOp)) != 1 {
			t.Error("not stored")
		}
		if rw := pushWrite(h, chatOp, "POST", subBody("op2"), "Origin", "https://evil.example"); on && rw.Code != http.StatusForbidden {
			t.Errorf("a cross-origin subscribe: %d", rw.Code)
		}
		if rw := pushWrite(h, chatOp, "DELETE", subBody("op1")); rw.Code != want(200) {
			t.Errorf("push %v: unsubscribe: %d", on, rw.Code)
		}
		csp := chatDo(h, chatOp, "GET", chatPagePath).Header().Get("Content-Security-Policy")
		if strings.Contains(csp, "worker-src") != on {
			t.Errorf("push %v: policy %q", on, csp)
		}
	}
}

// TestHubRunPushes: on a hub an agent of another instance pushes the room id
// and nothing else, a row whose sender is not pinned pushes nothing, and
// with no agents there is never a waiting push.
func TestHubRunPushes(t *testing.T) {
	room := ownerRoom(7, 1)
	e := startRun(t, func(e *runEnv) {
		e.p.waitingEvery = time.Millisecond
		e.p.store.Add(chatOp, sub("op"))
		r := dmRoom(room, "w9", "op", chatOp)
		r.Source = "hub"
		rs, _ := e.chat.Rooms(context.Background(), chatOp)
		e.chat.setRooms(chatOp, append(rs, r))
	}, asHub)
	e.waitMark(t, chatOp, room, "") // the catch-up baseline
	m := ChatMessage{ID: "m1", Kind: "msg", FromKind: "remote", From: "w9", Instance: "lab", Unverified: true, Text: "secret", Time: time.Now()}
	e.chat.setPage(chatOp, room, unread(m))
	e.chat.events <- ChatEvent{Kind: ChatEventMessage, Room: room, ID: "m1", FromKind: "remote"}
	e.waitMark(t, chatOp, room, "m1")
	if sent := e.fs.all(); len(sent) != 0 {
		t.Fatalf("pushed for an unverified row: %v", sent)
	}
	m.ID, m.Unverified, m.Time = "m2", false, time.Now()
	e.chat.setPage(chatOp, room, unread(m))
	e.chat.events <- ChatEvent{Kind: ChatEventMessage, Room: room, ID: "m2", FromKind: "remote"}
	eventually(t, "the push", func() bool { return len(e.fs.all()) == 1 })
	if s := e.fs.all()[0]; !strings.HasSuffix(s, ` {"v":1,"room":"`+room+`","new":true}`) {
		t.Fatalf("sent %q", s)
	}
	// The read route in the room, and Run's store of the mark.
	if rw := chatPost(e.g, chatOp, roomPath(room, "read"), `{"id":"m2"}`); rw.Code != http.StatusNoContent {
		t.Fatalf("read: %d %s", rw.Code, rw.Body)
	}
	eventually(t, "the opened mark", func() bool { return e.p.store.Opened(chatOp, room) })
	if len(e.fs.all()) != 1 {
		t.Fatalf("sent %v", e.fs.all())
	}
}

// TestOpenedRoomPushIsNotNew: once opened, a room's push lets the device name it.
func TestOpenedRoomPushIsNotNew(t *testing.T) {
	e := newTriggerEnv(t, asHub)
	room := ownerRoom(7, 1)
	e.list(room)
	e.p.store.Add(chatOp, sub("op"))
	e.p.setForeign(chatOp, map[string]bool{room: true})
	if err := e.p.store.SetOpened(chatOp, room); err != nil {
		t.Fatal(err)
	}
	if err := e.check(chatOp, room, unread(agentPost("m1", t0)), false); err != nil || len(e.fs.all()) != 1 {
		t.Fatalf("%v %v", err, e.fs.all())
	}
	if s := e.fs.all()[0]; !strings.HasSuffix(s, ` {"v":1,"room":"`+room+`"}`) {
		t.Fatalf("sent %q", s)
	}
}

// TestKnockBudget: maxKnocks unopened rooms of one owner push in a day, and
// no more, whatever it deletes and makes again and across a restart; another
// owner has its own.
func TestKnockBudget(t *testing.T) {
	e := newTriggerEnv(t, asHub)
	e.p.store.Add(chatOp, sub("op"))
	post := func(o, n int) bool {
		t.Helper()
		e.now = e.now.Add(time.Minute) // past the login's bound
		before := len(e.fs.all())
		if err := e.check(chatOp, ownerRoom(o, n), unread(agentPost(fmt.Sprint("m", e.now.Unix()), e.now)), false); err != nil || len(e.sched) != 0 {
			t.Fatalf("%v %v", err, e.sched)
		}
		return len(e.fs.all()) == before+1
	}
	foreign := map[string]bool{ownerRoom(8, 1): true}
	for n := range 40 {
		foreign[ownerRoom(7, n)] = true
	}
	e.list(slices.Collect(maps.Keys(foreign))...)
	e.p.setForeign(chatOp, foreign)
	start := e.now
	for n := range maxKnocks {
		if !post(7, n) {
			t.Fatalf("room %d did not knock", n)
		}
	}
	if post(7, maxKnocks) || post(7, 0) {
		t.Fatal("a knock past the budget, or a second for one room")
	}
	if !post(8, 1) {
		t.Fatal("another owner's room did not knock")
	}
	// The rooms go and come back.
	e.p.setForeign(chatOp, map[string]bool{})
	if len(e.p.store.f.Logins[chatOp].Knocked) != 0 {
		t.Fatal("a room no longer listed is kept")
	}
	e.p.setForeign(chatOp, foreign)
	if post(7, 0) || post(7, 30) {
		t.Fatal("rooms made again knock past the budget")
	}
	// A restart.
	e.p.store = openStore(t, e.p.dir, chatOp)
	if post(7, 1) || post(7, 31) || post(8, 1) != true {
		t.Fatal("a restart changed the counts")
	}
	if e.p.store = openStore(t, e.p.dir, chatOp); post(8, 1) {
		t.Fatal("a restart forgot that a room knocked")
	}
	// A day later the owner has knocks again.
	e.now = start.Add(knockWindow + time.Minute)
	if !post(7, 32) {
		t.Fatal("no knock a day later")
	}
}

// TestCatchUpNeverKnocks: a restart or a reconnect only moves the mark of an
// unopened room, however new its message is, and spends no knock.
func TestCatchUpNeverKnocks(t *testing.T) {
	e := newTriggerEnv(t, asHub)
	room := ownerRoom(7, 1)
	e.list(room)
	e.p.store.Add(chatOp, sub("op"))
	e.p.setForeign(chatOp, map[string]bool{room: true})
	e.p.store.SetMark(chatOp, room, PushMark{ID: "m0", At: t0.Add(-time.Minute)})
	if err := e.check(chatOp, room, unread(agentPost("m1", t0)), true); err != nil || len(e.fs.all()) != 0 {
		t.Fatalf("%v %v", err, e.fs.all())
	}
	if m, _ := e.p.store.Mark(chatOp, room); m.ID != "m1" {
		t.Fatalf("mark %+v", m)
	}
	if err := e.check(chatOp, room, unread(agentPost("m2", t0.Add(time.Second))), false); err != nil || len(e.fs.all()) != 1 {
		t.Fatalf("the next message did not knock: %v %v", err, e.fs.all())
	}
}

// A knock whose write fails is not spent: the retry sends it.
func TestKnockFailedWriteIsNotSpent(t *testing.T) {
	e := newTriggerEnv(t, asHub)
	room := ownerRoom(7, 1)
	e.list(room)
	e.p.store.Add(chatOp, sub("op"))
	e.p.setForeign(chatOp, map[string]bool{room: true})
	if os.Geteuid() == 0 {
		t.Skip("root writes in any directory")
	}
	os.Chmod(e.p.dir, 0o500)
	t.Cleanup(func() { os.Chmod(e.p.dir, 0o700) })
	if err := e.check(chatOp, room, unread(agentPost("m1", t0)), false); err == nil || len(e.fs.all()) != 0 {
		t.Fatalf("%v %v", err, e.fs.all())
	}
	os.Chmod(e.p.dir, 0o700)
	if err := e.check(chatOp, room, unread(agentPost("m1", t0)), false); err != nil || len(e.fs.all()) != 1 {
		t.Fatalf("the retry: %v %v", err, e.fs.all())
	}
}

// TestCheckBoundsALoginsPushes: a login gets pushesPerMinute over all its
// rooms; the next room is checked again when the minute allows and pushes
// then.
func TestCheckBoundsALoginsPushes(t *testing.T) {
	e := newTriggerEnv(t)
	e.p.store.Add(chatOp, sub("op"))
	page := unread(agentPost("m1", t0))
	for n := range pushesPerMinute + 1 {
		e.now = t0.Add(time.Duration(n) * time.Second)
		e.list(testRoom(100 + n))
		if err := e.check(chatOp, testRoom(100+n), page, false); err != nil {
			t.Fatal(err)
		}
	}
	last := testRoom(100 + pushesPerMinute)
	if len(e.fs.all()) != 6 || !slices.Equal(e.sched, []string{last + " 54s"}) {
		t.Fatalf("%d pushes, scheduled %v", len(e.fs.all()), e.sched)
	}
	if _, ok := e.p.store.Mark(chatOp, last); ok {
		t.Fatal("the held message moved the mark")
	}
	e.now = t0.Add(time.Minute)
	if err := e.check(chatOp, last, page, false); err != nil || len(e.fs.all()) != 7 {
		t.Fatalf("the held push: %v, %d", err, len(e.fs.all()))
	}
}

// TestSchedulerChecksTheLongestHeldFirst: with more busy rooms than the
// login's bound, a room held back earlier goes before one held back later,
// whatever their ids.
func TestSchedulerChecksTheLongestHeldFirst(t *testing.T) {
	e := newTriggerEnv(t)
	e.p.store.Add(chatOp, sub("op"))
	q := newPushScheduler(context.Background(), e.p, chatOp)
	rooms := []ChatRoom{}
	for n := range pushesPerMinute + 2 {
		id := testRoom(100 + n)
		rooms = append(rooms, dmRoom(id, "w1", "op", chatOp))
		e.chat.setPage(chatOp, id, unread(agentPost("m1", t0)))
	}
	e.chat.setRooms(chatOp, rooms)
	run := func(ids ...ChatRoom) {
		q.mu.Lock()
		clear(q.due)
		for _, r := range ids {
			q.due[r.ID] = time.Now().Add(-time.Millisecond)
		}
		q.mu.Unlock()
		q.runDue()
	}
	run(rooms...) // the last two are held
	for _, r := range rooms[:pushesPerMinute] {
		e.chat.setPage(chatOp, r.ID, unread(agentPost("m2", t0.Add(time.Second))))
	}
	run(rooms...) // all are held now
	e.now = t0.Add(time.Minute)
	run(rooms...)
	sent := e.fs.all()
	if len(sent) != 2*pushesPerMinute {
		t.Fatalf("%d pushes", len(sent))
	}
	for i, r := range rooms[pushesPerMinute:] {
		if !strings.Contains(sent[pushesPerMinute+i], r.ID) {
			t.Fatalf("push %d is %s, want the room held longest, %s", pushesPerMinute+i, sent[pushesPerMinute+i], r.ID)
		}
	}
}

// TestSendsAreBoundedInTheProcess: no more than maxSends requests are under
// way over all logins.
func TestSendsAreBoundedInTheProcess(t *testing.T) {
	e := newTriggerEnv(t)
	logins := []string{chatOp, "c@x"}
	for _, l := range logins {
		for i := range maxSubsPerLogin {
			e.p.store.Add(l, sub(fmt.Sprint(l, i)))
		}
	}
	var now, peak atomic.Int32
	free := make(chan struct{})
	e.fs.hook = func(context.Context) {
		n := now.Add(1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		<-free
		now.Add(-1)
	}
	var wg sync.WaitGroup
	for _, l := range logins {
		wg.Go(func() { e.p.notify(context.Background(), l, roomCore, false) })
	}
	eventually(t, "a full set of sends", func() bool { return now.Load() == maxSends })
	time.Sleep(50 * time.Millisecond) // room for one more to start
	close(free)
	wg.Wait()
	if peak.Load() != 8 || len(e.fs.all()) != 2*maxSubsPerLogin {
		t.Fatalf("at most %d at once, %d in all", peak.Load(), len(e.fs.all()))
	}
}

// TestReadRouteNeverWaitsForPush: with every send stuck and the push store
// in the middle of a slow write, the read route and a chat event still
// return at once.
func TestReadRouteNeverWaitsForPush(t *testing.T) {
	e := newTriggerEnv(t, asHub)
	e.p.store.Add(chatOp, sub("op"))
	stuck := make(chan struct{})
	e.fs.hook = func(context.Context) { <-stuck }
	sent := make(chan struct{})
	go func() { defer close(sent); e.p.notify(context.Background(), chatOp, roomCore, false) }()
	eventually(t, "a send", func() bool { return len(e.p.sends) == 1 })
	e.p.store.mu.Lock()
	done := make(chan int, 1)
	go func() {
		code := 0
		for range openedQueue + 2 { // past a full queue too
			code = chatPost(e.g, chatOp, roomPath(roomCore, "read"), `{"id":"m1"}`).Code
		}
		e.g.events.publish(ChatEvent{Kind: ChatEventMessage, Room: roomCore, ID: "m1", FromKind: "agent"})
		done <- code
	}()
	select {
	case code := <-done:
		if code != http.StatusNoContent && code != http.StatusTooManyRequests {
			t.Errorf("read: %d", code)
		}
	case <-time.After(10 * time.Second):
		t.Error("the read route waited for the push")
	}
	e.p.store.mu.Unlock()
	close(stuck)
	<-sent
}

// TestStoreBoundsOpenedAndKnocked: opened and knocked rooms share one bound,
// and a knocked room goes before an opened one.
func TestStoreBoundsOpenedAndKnocked(t *testing.T) {
	s := openStore(t, privDir(t), "op@x")
	e := &pushLogin{Knocked: []string{ownerRoom(1, 1), ownerRoom(1, 2)}}
	for n := range maxOpened - 2 {
		e.Opened = append(e.Opened, testRoom(n))
	}
	s.f.Logins["op@x"] = e
	for n := range 3 {
		if err := s.SetOpened("op@x", ownerRoom(2, n)); err != nil {
			t.Fatal(err)
		}
	}
	e = s.f.Logins["op@x"]
	if len(e.Knocked) != 0 || len(e.Opened) != maxOpened || s.Opened("op@x", testRoom(0)) || !s.Opened("op@x", testRoom(1)) {
		t.Fatalf("%d knocked, %d opened", len(e.Knocked), len(e.Opened))
	}
	// Opening a room that knocked moves it.
	s.f.Logins["op@x"] = &pushLogin{Knocked: []string{ownerRoom(1, 1)}}
	if err := s.SetOpened("op@x", ownerRoom(1, 1)); err != nil || len(s.f.Logins["op@x"].Knocked) != 0 {
		t.Fatalf("%v %+v", err, s.f.Logins["op@x"])
	}
}

// Past maxKnockOwners a new owner gets no knock, and no owner's count is
// dropped for it.
func TestStoreBoundsKnockOwners(t *testing.T) {
	s := openStore(t, privDir(t), "op@x")
	for o := range maxKnockOwners {
		if ok, err := s.Knock("op@x", ownerID(o), ownerRoom(o, 1), PushMark{ID: "m", At: t0}, t0); !ok || err != nil {
			t.Fatalf("owner %d: %v %v", o, ok, err)
		}
	}
	ok, err := s.Knock("op@x", ownerID(99), ownerRoom(99, 1), PushMark{ID: "m", At: t0}, t0)
	if ok || err != nil || len(s.f.Logins["op@x"].Knocks) != maxKnockOwners {
		t.Fatalf("%v %v, %d owners", ok, err, len(s.f.Logins["op@x"].Knocks))
	}
	if _, marked := s.Mark("op@x", ownerRoom(99, 1)); !marked {
		t.Fatal("a refused knock moved no mark")
	}
	later := t0.Add(knockWindow)
	if ok, _ := s.Knock("op@x", ownerID(99), ownerRoom(99, 1), PushMark{ID: "m", At: later}, later); !ok || len(s.f.Logins["op@x"].Knocks) != 1 {
		t.Fatalf("a day later: %v, %d owners", ok, len(s.f.Logins["op@x"].Knocks))
	}
}

// TestStoreFitsFullLogins: the store holds this many logins with every bound
// reached, and the knocks add little to one.
func TestStoreFitsFullLogins(t *testing.T) {
	full := func(l int) *pushLogin {
		e := &pushLogin{Seen: map[string]PushMark{}, Knocks: map[string][]int64{}}
		for i := range maxSubsPerLogin {
			x := sub(strings.Repeat("e", 900) + fmt.Sprint(l, i))
			e.Subs = append(e.Subs, PushSub{Subscription: x, Created: t0.Add(123456789)})
		}
		for n := range maxSeen {
			e.Seen[ownerRoom(n, n)] = PushMark{ID: ownerID(n) + "." + strings.Repeat("0", 32), At: t0.Add(123456789)}
		}
		for n := range maxOpened {
			e.Opened = append(e.Opened, ownerRoom(n, n))
		}
		for o := range maxKnockOwners {
			e.Knocks[ownerID(o)] = slices.Repeat([]int64{t0.Unix()}, maxKnocks)
		}
		return e
	}
	one, _ := json.Marshal(full(0))
	knocks, _ := json.Marshal(full(0).Knocks)
	t.Logf("a full login: %d bytes, %d of them knocks", len(one), len(knocks))
	if len(knocks) > 12<<10 {
		t.Errorf("a login's knocks take %d bytes", len(knocks))
	}
	dir := privDir(t)
	s := openStore(t, dir, "l0", "l1", "l2", "l3", "l4")
	if err := s.update(func(f *pushFile) error {
		for l := range 5 {
			f.Logins[fmt.Sprint("l", l)] = full(l)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(dir, pushStoreFile)); err != nil || fi.Size() > maxPushStore {
		t.Fatalf("%v %v", fi, err)
	}
}
