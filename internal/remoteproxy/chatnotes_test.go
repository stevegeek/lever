package remoteproxy

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stevegeek/lever/v2/internal/chathook"
)

// hookService is a sample service: it links every T<number> of a message.
type hookService struct {
	mu     sync.Mutex
	asked  []string // each call's body
	broken bool
}

func (s *hookService) got() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.asked
	s.asked = nil
	return out
}

func (s *hookService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, _ := io.ReadAll(r.Body)
	s.asked = append(s.asked, string(b))
	if s.broken {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	var in struct {
		Room     struct{ Contacts bool }
		Messages []struct{ ID, Text string }
	}
	_ = json.Unmarshal(b, &in)
	notes := []map[string]string{}
	for _, m := range in.Messages {
		for _, w := range strings.Fields(m.Text) {
			if strings.HasPrefix(w, "T") {
				n := map[string]string{"id": m.ID, "match": w, "href": "https://work.example/t/" + w[1:]}
				if !in.Room.Contacts {
					n["title"] = "ticket " + w[1:]
				}
				notes = append(notes, n)
			}
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"v": 1, "ttl": 60, "notes": notes})
}

func startHook(t *testing.T, rooms []string, contacts bool) (*hookService, ChatHook) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "hook") // a socket path is short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	s := &hookService{}
	ln, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: s}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })
	u, err := chathook.ParseLink("https://work.example/t/")
	if err != nil {
		t.Fatal(err)
	}
	return s, ChatHook{Rooms: rooms, Contacts: contacts, Book: &chathook.Book{Client: &chathook.Client{Name: "tickets", Socket: filepath.Join(dir, "s"), Links: []*url.URL{u}}}}
}

func TestRoomNotes(t *testing.T) {
	fc := newFakeChat()
	fc.setPage(chatOp, roomOpW1, ChatPage{Messages: []ChatMessage{
		{ID: "m1", Seq: 1, Kind: "msg", FromKind: "agent", From: "w1", Text: "T12 is done", Time: t0},
		{ID: "m2", Seq: 2, Kind: "system", FromKind: "system", Text: "T1 started", Time: t0},
		{ID: "m3", Seq: 3, Kind: "msg", FromKind: "user", From: "op", Files: []ChatFile{{Name: "T1.txt"}}, Time: t0},
		{ID: "m4", Seq: 4, Kind: "msg", FromKind: "remote", Instance: "lab", Person: "boss@lab", Text: "ok", Time: t0},
		{ID: "m5", Seq: 5, Kind: "msg", FromKind: "remote", Instance: "lab", From: "w9", Text: "ok", Time: t0}}})
	fc.setPage(chatOp, roomCore, ChatPage{Messages: []ChatMessage{{ID: "c1", Seq: 1, Kind: "msg", FromKind: "agent", From: "w1", Text: "T3", Time: t0}}})
	svc, hook := startHook(t, []string{roomOpW1, "core", "direct"}, false)
	cfg := chatAPIConfig(t, newPageHub(t), fc)
	cfg.Hooks = []ChatHook{hook}
	h := newTestHandler(cfg)

	rw := chatDo(h, chatOp, "GET", roomPath(roomOpW1, "notes")+"?limit=50")
	want := `{"notes":{"m1":[{"match":"T12","href":"https://work.example/t/12","title":"ticket 12"}],"m4":[],"m5":[]},"next":`
	if rw.Code != http.StatusOK || !strings.HasPrefix(rw.Body.String(), want) {
		t.Fatalf("%d %s", rw.Code, rw.Body)
	}
	// Lever's lines, a message with no text and a login of another instance
	// are not told.
	asked := svc.got()
	if len(asked) != 1 || !strings.HasSuffix(asked[0], `"messages":[{"id":"m1","from":"w1","kind":"agent","text":"T12 is done"},{"id":"m4","from":"","kind":"user","instance":"lab","text":"ok"},{"id":"m5","from":"w9","kind":"agent","instance":"lab","text":"ok"}]}`) {
		t.Fatalf("asked %q", asked)
	}
	if got := fc.got(); got[len(got)-1] != "history "+chatOp+" "+roomOpW1+" 0 50" {
		t.Fatalf("read %q: want the page as the login", got)
	}

	// The room list says where to ask. A room with a contact needs contacts:
	// true, and a room of two is never meant by its name.
	var list struct{ Rooms []ChatRoom }
	if err := json.Unmarshal(chatDo(h, chatOp, "GET", "/lever/api/rooms").Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	for _, r := range list.Rooms {
		if r.Notes != (r.ID == roomOpW1) {
			t.Errorf("room %s %s: notes %v", r.Name, r.ID, r.Notes)
		}
	}
	for _, c := range []struct {
		login, room string
		code        int
	}{{chatOp, roomCore, 404}, {chatOp, roomOpW2, 404}, {chatOp, roomNoBody, 404}, {"c@x", roomOpW1, 404}, {"c@x", roomCore, 404}} {
		if rw := chatDo(h, c.login, "GET", roomPath(c.room, "notes")); rw.Code != c.code {
			t.Errorf("%s %s: %d %s", c.login, c.room, rw.Code, rw.Body)
		}
	}
	if rw := chatDo(h, chatOp, "GET", roomPath(roomOpW1, "notes")+"?limit=0"); rw.Code != 400 {
		t.Errorf("a bad query: %d", rw.Code)
	}
	if a := svc.got(); len(a) != 0 {
		t.Fatalf("asked %q", a)
	}
}

// With contacts: true the service reads a room with a contact, is told so,
// and the contact gets what it adds.
func TestRoomNotesWithContacts(t *testing.T) {
	fc := newFakeChat()
	page := ChatPage{Messages: []ChatMessage{{ID: "c1", Seq: 1, Kind: "msg", FromKind: "agent", From: "w1", Text: "T3", Time: t0}}}
	fc.setPage(chatOp, roomCore, page)
	fc.setPage("c@x", roomCore, page)
	svc, hook := startHook(t, []string{"core"}, true)
	cfg := chatAPIConfig(t, newPageHub(t), fc)
	cfg.Hooks = []ChatHook{hook}
	h := newTestHandler(cfg)
	for _, login := range []string{chatOp, "c@x"} {
		rw := chatDo(h, login, "GET", roomPath(roomCore, "notes"))
		if rw.Code != 200 || !strings.HasPrefix(rw.Body.String(), `{"notes":{"c1":[{"match":"T3","href":"https://work.example/t/3"}]}`) {
			t.Fatalf("%s: %d %s", login, rw.Code, rw.Body)
		}
	}
	if a := svc.got(); len(a) != 1 || !strings.Contains(a[0], `"room":{"id":"`+roomCore+`","name":"core","contacts":true}`) {
		t.Fatalf("asked %q", a)
	}
}

// A room of another owner is never meant by the name that owner gave it.
func TestHookRoomsByName(t *testing.T) {
	_, hook := startHook(t, []string{"core"}, false)
	g := newTestHandler(Config{AllowedUsers: []string{chatOp}, Operators: []string{chatOp}, Hooks: []ChatHook{hook}}).(*gate)
	for source, want := range map[string]int{"config": 1, "page": 1, "hub": 0, "retired": 0, "": 0} {
		if hooks, _ := g.hooksOf(chatOp, &ChatRoom{ID: roomCore, Name: "core", Label: "core", Source: source}); len(hooks) != want {
			t.Errorf("source %q: %d hooks", source, len(hooks))
		}
	}
	// By its id: any room but a retired one.
	hook.Rooms = []string{roomCore}
	g.cfg.Hooks = []ChatHook{hook}
	for source, want := range map[string]int{"hub": 1, "": 1, "retired": 0} {
		if hooks, _ := g.hooksOf(chatOp, &ChatRoom{ID: roomCore, Name: "x", Source: source}); len(hooks) != want {
			t.Errorf("by id, source %q: %d hooks", source, len(hooks))
		}
	}
}

// all_rooms: every room of any owner, but a retired one, and one with a
// contact only with contacts: true.
func TestHookAllRooms(t *testing.T) {
	_, hook := startHook(t, nil, false)
	hook.AllRooms = true
	g := newTestHandler(Config{AllowedUsers: []string{chatOp, "c@x"}, Operators: []string{chatOp}, Hooks: []ChatHook{hook}}).(*gate)
	for _, contacts := range []bool{false, true} {
		g.cfg.Hooks[0].Contacts = contacts
		for source, want := range map[string]int{"config": 1, "page": 1, "hub": 1, "": 1, "retired": 0} {
			rm := ChatRoom{ID: roomCore, Source: source}
			if hooks, _ := g.hooksOf(chatOp, &rm); len(hooks) != want {
				t.Errorf("source %q: %d hooks", source, len(hooks))
			}
			if !contacts {
				want = 0
			}
			if hooks, _ := g.hooksOf("c@x", &rm); len(hooks) != want {
				t.Errorf("source %q, read by a contact, contacts %v: %d hooks", source, contacts, len(hooks))
			}
			rm.Contacts = true
			if hooks, _ := g.hooksOf(chatOp, &rm); len(hooks) != want {
				t.Errorf("source %q, with a contact, contacts %v: %d hooks", source, contacts, len(hooks))
			}
		}
	}
}

// A service that fails costs the page nothing but the links.
func TestRoomNotesWhenTheServiceFails(t *testing.T) {
	fc := newFakeChat()
	fc.setPage(chatOp, roomOpW1, ChatPage{Messages: []ChatMessage{{ID: "m1", Seq: 1, Kind: "msg", FromKind: "agent", From: "w1", Text: "T12", Time: t0}}})
	svc, hook := startHook(t, []string{roomOpW1}, false)
	svc.broken = true
	cfg := chatAPIConfig(t, newPageHub(t), fc)
	cfg.Hooks = []ChatHook{hook}
	h := newTestHandler(cfg)
	for range 2 {
		if rw := chatDo(h, chatOp, "GET", roomPath(roomOpW1, "notes")); rw.Code != 200 || !strings.HasPrefix(rw.Body.String(), `{"notes":{},"next":`) {
			t.Fatalf("%d %s", rw.Code, rw.Body)
		}
	}
	if a := svc.got(); len(a) != 1 {
		t.Fatalf("%d calls: want one, then a wait", len(a))
	}
	if rw := chatDo(h, chatOp, "GET", roomPath(roomOpW1, "messages")); rw.Code != 200 || !strings.Contains(rw.Body.String(), "T12") {
		t.Fatalf("the messages: %d", rw.Code)
	}
}

// Without chat.hooks the route is not there.
func TestNoHooksNoRoute(t *testing.T) {
	h := newTestHandler(chatAPIConfig(t, newPageHub(t), newFakeChat()))
	if rw := chatDo(h, chatOp, "GET", roomPath(roomOpW1, "notes")); rw.Code != 404 {
		t.Fatalf("%d", rw.Code)
	}
	if rw := chatDo(h, chatOp, "GET", "/lever/api/rooms"); strings.Contains(rw.Body.String(), `"notes"`) {
		t.Fatal(fmt.Sprint("the list: ", rw.Body))
	}
}
