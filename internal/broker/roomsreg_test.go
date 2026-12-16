package broker

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/rooms"
)

// roomsFixture is a spawn environment ("test-manager", slug "appname";
// config worker "worker"; template "session", which the manager may spawn
// from and which names room:pool) with these records:
//
//	s-mine   the manager's
//	s-mine2  the manager's
//	s-theirs the operator's
//	s-sealed the manager's, sealed at spawn
//	s-gone   of a template no longer configured
//	s-moved  not where its template puts it
//	s-dead   destroyed
func roomsFixture(t *testing.T, opts ...func(*TemplateSpec)) *spawnEnv {
	t.Helper()
	rec := func(name, by, tmpl, dir, st string, sealed bool) AgentRecord {
		return AgentRecord{Name: name, Template: tmpl, CreatedBy: by, State: st, Dir: dir, Sealed: sealed}
	}
	saved := AgentsState{Agents: []AgentRecord{
		rec("s-mine", "test-manager", "session", "sessions/s-mine", AgentActive, false),
		rec("s-mine2", "test-manager", "session", "sessions/s-mine2", AgentActive, false),
		rec("s-theirs", operatorActor, "session", "sessions/s-theirs", AgentActive, false),
		rec("s-sealed", "test-manager", "session", "sessions/s-sealed", AgentActive, true),
		rec("s-gone", "test-manager", "removed", "removed/s-gone", AgentActive, false),
		rec("s-moved", "test-manager", "session", "elsewhere/s-moved", AgentActive, false),
		rec("s-dead", "test-manager", "session", "sessions/s-dead", AgentDestroyed, false),
	}}
	opts = append([]func(*TemplateSpec){func(t *TemplateSpec) { t.ManagerMay = true; t.MaxInstances = 8; t.Rooms = []string{"pool"} }}, opts...)
	e := newSpawnEnv(t, saved, opts...)
	setRooms(t, e.b, rooms.Named{Name: "pool"})
	return e
}

// The registry reports active spawned agents only, with the seal of the
// record or the template, the manager rule, and the template's rooms only
// while the template is configured and the agent is in place.
func TestSpawnedRegistry(t *testing.T) {
	e := roomsFixture(t)
	reg := spawnedRegistry{e.b}
	for _, tc := range []struct {
		name string
		ok   bool
		want rooms.Spawned
	}{
		{"s-mine", true, rooms.Spawned{ManagerMay: true, Rooms: []string{"pool"}}},
		{"s-theirs", true, rooms.Spawned{Rooms: []string{"pool"}}},
		{"s-sealed", true, rooms.Spawned{Sealed: true, ManagerMay: true, Rooms: []string{"pool"}}},
		{"s-gone", true, rooms.Spawned{}},
		{"s-moved", true, rooms.Spawned{ManagerMay: true}},
		{"s-dead", false, rooms.Spawned{}},
		{"worker", false, rooms.Spawned{}},
		{"appname", false, rooms.Spawned{}},
		{"nope", false, rooms.Spawned{}},
	} {
		got, ok := reg.Spawned(tc.name)
		if ok != tc.ok || got.Sealed != tc.want.Sealed || got.ManagerMay != tc.want.ManagerMay || !slices.Equal(got.Rooms, tc.want.Rooms) {
			t.Errorf("Spawned(%s) = %+v %v, want %+v %v", tc.name, got, ok, tc.want, tc.ok)
		}
	}
	names := reg.Names()
	slices.Sort(names)
	if want := []string{"s-gone", "s-mine", "s-mine2", "s-moved", "s-sealed", "s-theirs"}; !slices.Equal(names, want) {
		t.Fatalf("Names = %v, want %v", names, want)
	}
}

// A template that sets messaging: none now seals its running agents,
// whatever their records say; a template that drops it never unseals one.
func TestSpawnedRegistrySealedByTemplate(t *testing.T) {
	e := roomsFixture(t, func(t *TemplateSpec) { t.Sealed = true })
	if sp, _ := (spawnedRegistry{e.b}).Spawned("s-mine"); !sp.Sealed {
		t.Fatal("the template's seal was not applied")
	}
	if _, err := e.b.resolveMsgTarget("test-manager", "agent:s-mine"); !errors.Is(err, errUnknownRecipient) {
		t.Fatalf("manager -> agent sealed by its template: %v", err)
	}
	if _, err := e.b.resolveMsgTarget("s-mine", "user:manager"); !errors.Is(err, errSealedCaller) {
		t.Fatalf("agent sealed by its template -> manager: %v", err)
	}
	e2 := roomsFixture(t)
	if sp, _ := (spawnedRegistry{e2.b}).Spawned("s-sealed"); !sp.Sealed {
		t.Fatal("an unsealed template unsealed a sealed record")
	}
}

// party maps a certificate CN, never a slug alias.
func TestParty(t *testing.T) {
	e := roomsFixture(t)
	for cn, want := range map[string]string{"test-manager": "agent:appname", "worker": "agent:worker", "s-mine": "agent:s-mine"} {
		if p, ok := e.b.party(cn); !ok || p.String() != want {
			t.Errorf("party(%s) = %v %v, want %s", cn, p, ok, want)
		}
	}
	for _, cn := range []string{"appname", "s-gone", "s-dead", "nope", ""} {
		if p, ok := e.b.party(cn); ok {
			t.Errorf("party(%s) = %v, want none", cn, p)
		}
	}
}

// The /msg routes against the fixture, through their handlers: every pair
// the rooms table allows is sent, and every other is refused with the one
// unknown-recipient text.
func TestMsgRoutesFollowRooms(t *testing.T) {
	e := roomsFixture(t)
	rt := &fakeMsgRuntime{WorkerRuntime: e.rt}
	e.b.runtime = rt
	e.b.sent = &sentRecord{dir: filepath.Join(t.TempDir(), "sent-ledger")} // a room post is never sent unrecorded
	for _, n := range []string{"appname", "worker", "s-mine", "s-mine2", "s-theirs", "s-sealed"} {
		e.setAgentPhase(n, "running")
	}
	for _, tc := range []struct {
		from, to string
		want     bool
	}{
		{"test-manager", "worker", true},    // agent:worker
		{"worker", "user:manager", true},    // agent:worker
		{"test-manager", "s-mine", true},    // agent:s-mine
		{"s-mine", "user:manager", true},    // agent:s-mine
		{"s-mine", "s-mine2", true},         // room:pool, through the template
		{"s-mine", "s-theirs", true},        // room:pool: every instance, whoever spawned it
		{"s-mine", "s-mine", true},          // a note to itself
		{"test-manager", "appname", true},   // the manager's note to itself
		{"test-manager", "s-theirs", false}, // the operator's agent
		{"s-theirs", "user:manager", false}, // and back
		{"test-manager", "s-sealed", false}, // sealed: in no room
		{"s-mine", "s-sealed", false},
		{"worker", "s-mine", false}, // no shared room
		{"s-mine", "worker", false},
		{"test-manager", "s-gone", false}, // its template is gone
		{"worker", "nope", false},
	} {
		rec := callWorker(t, e.b, "/msg/send", `{"to":"`+tc.to+`","body":"x"}`, tc.from)
		if got := rec.Code == 200; got != tc.want {
			t.Errorf("%s -> %s: %d %s", tc.from, tc.to, rec.Code, rec.Body)
			continue
		}
		if !tc.want && (rec.Code != 403 || !strings.Contains(rec.Body.String(), "no such agent, or none you share a room with")) {
			t.Errorf("%s -> %s: refusal %d %q is not the unknown-recipient one", tc.from, tc.to, rec.Code, rec.Body)
		}
	}
}

// msgRecipients is Peers read through the broker: the agents the caller
// shares a room with that it can be routed to, itself when it may write a
// note to itself, and the manager by its alias.
func TestMsgRecipientsArePeers(t *testing.T) {
	e := roomsFixture(t)
	for _, caller := range []string{"test-manager", "worker", "s-mine", "s-theirs", "s-sealed"} {
		self, _ := e.b.party(caller)
		var want []string
		if self.Name == e.b.managerSlug {
			want = append(want, "agent:"+e.b.managerSlug)
		}
		var agents []string
		for _, p := range e.b.rooms.Peers(self) {
			if p.Name == e.b.managerSlug {
				want = append(want, managerAlias)
				continue
			}
			if _, _, _, ok := e.b.identity(p.Name); ok {
				agents = append(agents, "agent:"+p.Name)
			}
		}
		if len(e.b.rooms.Rooms(self)) > 0 && self.Name != e.b.managerSlug {
			agents = append(agents, "agent:"+self.Name)
		}
		slices.Sort(agents)
		want = append(want, agents...)
		if e.b.sealedAgent(caller) {
			want = nil
		}
		got := e.b.msgRecipients(caller)
		if !slices.Equal(got, want) {
			t.Errorf("recipients(%s) = %v, want %v", caller, got, want)
		}
		for _, addr := range got {
			if _, err := e.b.resolveMsgTarget(caller, addr); err != nil {
				t.Errorf("%s lists %s, which it cannot send to: %v", caller, addr, err)
			}
		}
	}
	if got, want := e.b.msgRecipients("test-manager"), []string{"agent:appname", "agent:s-mine", "agent:s-mine2", "agent:worker"}; !slices.Equal(got, want) {
		t.Fatalf("manager's recipients = %v, want %v", got, want)
	}
}

// /msg/list: the manager reads the inbox of an agent it shares a room with,
// and its own; a worker only its own, and only while it is in a room.
func TestMsgListFollowsRooms(t *testing.T) {
	e := roomsFixture(t)
	for _, tc := range []struct {
		caller, worker, want string
	}{
		{"test-manager", "", "appname"},
		{"test-manager", "worker", "worker"},
		{"test-manager", "s-mine", "s-mine"},
		{"test-manager", "s-theirs", ""},
		{"test-manager", "s-sealed", ""},
		{"test-manager", "s-gone", ""},
		{"s-mine", "", "s-mine"},
		{"s-mine", "s-mine2", ""},
		{"s-theirs", "", "s-theirs"}, // room:pool
		{"s-sealed", "", ""},
	} {
		got, err := e.b.resolveListSubject(tc.caller, tc.worker)
		if (err == nil) != (tc.want != "") || got != tc.want {
			t.Errorf("list(%s, %q) = %q %v, want %q", tc.caller, tc.worker, got, err, tc.want)
		}
	}
	// Without the room the operator's agent is in no room at all.
	setRooms(t, e.b)
	e.b.workers.mu.Lock()
	tm := e.b.workers.templates["session"]
	tm.Rooms = nil
	e.b.workers.templates["session"] = tm
	e.b.workers.mu.Unlock()
	if _, err := e.b.resolveListSubject("s-theirs", ""); err == nil {
		t.Fatal("an agent in no room read its inbox")
	}
}

// No rooms table (a config the table refused) refuses every message
// between agents; the manager's note to itself still goes.
func TestNoRoomsTableRefusesAll(t *testing.T) {
	e := roomsFixture(t)
	// The start's sweep reads these fields: let it end before the swap.
	e.b.sweepJob.Wait()
	e.b.rooms = nil
	for _, tc := range [][2]string{{"test-manager", "worker"}, {"worker", "user:manager"}, {"s-mine", "s-mine2"}, {"worker", "worker"}} {
		if _, err := e.b.resolveMsgTarget(tc[0], tc[1]); !errors.Is(err, errUnknownRecipient) {
			t.Errorf("%s -> %s with no table: %v", tc[0], tc[1], err)
		}
	}
	if _, err := e.b.resolveMsgTarget("test-manager", "appname"); err != nil {
		t.Fatalf("the manager's note to itself: %v", err)
	}
	if got := e.b.newRooms(rooms.Config{Manager: "someone-else"}); got != nil {
		t.Fatal("a table built for another manager")
	}
	if got := e.b.newRooms(rooms.Config{Manager: "appname", Workers: []string{"worker", "worker"}}); got != nil {
		t.Fatal("a table from a config rooms.New refuses")
	}
}

// sendersOutsideRooms are the only functions that may send to an agent
// without a room check (plan section 3, row 9): the host operator's note,
// directive notices, service-host notices and queue notices, plus the
// /msg/send path and the queue's delivery, which run resolveMsgTarget, the
// web chat send and its delivery queue, which run chatRoom, and the send
// primitives themselves. A new caller fails this test until it is reviewed.
var sendersOutsideRooms = map[string]bool{
	"handleOperatorNote":  true, // the host user's socket
	"handleDirectiveSend": true,
	"announceHostBack":    true,
	"sendQueueNotice":     true,
	"handleMsgSend":       true, // a note to oneself only; every other send is postRoom's
	"deliverGuarded":      true, // the disk queue: queuedStillAllowed (the room) again at delivery
	"sendRecorded":        true, // sendRecordedPost with no room post
	"sendRecordedPost":    true, // beginSend then finishSend
	"finishSend":          true, // the pane lock, then finishSendLocked
	"finishSendLocked":    true, // the paste after a record
	"deliver":             true, // the pane lock, then paste
	"paste":               true, // the one caller of runtime.Message; logs DELIVERY_FAILED
	"deliverRoom":         true, // postRoom's delivery to one recipient Address chose; beginSend after the post is stored
	"drainWeb":            true, // the in-memory queue: finishSend of posts postRoom stored, after stillDeliverable
	// A message of another instance in a shared room (T2031), delivered as
	// information: handleForeign verified the sender's signature against the
	// key the pinned server vouched for, that the sender may name this
	// agent there, and the budget; it goes only to a running agent of the
	// room, and the room check runs again in the pane lock.
	"deliverForeign": true,
}

// Every call of sendRecorded, beginSend, finishSend, deliver or runtime.Message in the broker's
// own code is in a function on the list.
func TestSendersAreOnlyTheListedOnes(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	seen := map[string]bool{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, f, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				sends := sel.Sel.Name == "sendRecorded" || sel.Sel.Name == "sendRecordedPost" || sel.Sel.Name == "beginSend" || sel.Sel.Name == "finishSend" || sel.Sel.Name == "finishSendLocked" || sel.Sel.Name == "deliver" || sel.Sel.Name == "paste"
				if sel.Sel.Name == "Message" {
					if inner, ok := sel.X.(*ast.SelectorExpr); ok && inner.Sel.Name == "runtime" {
						sends = true
					}
				}
				if !sends {
					return true
				}
				seen[fn.Name.Name] = true
				if !sendersOutsideRooms[fn.Name.Name] {
					t.Errorf("%s: %s calls %s, which is not on the reviewed list of senders", fset.Position(call.Pos()), fn.Name.Name, sel.Sel.Name)
				}
				return true
			})
		}
	}
	// A stale entry would let a new function of that name through unseen.
	for name := range sendersOutsideRooms {
		if !seen[name] {
			t.Errorf("%s is on the list but sends nothing: remove it", name)
		}
	}
}
