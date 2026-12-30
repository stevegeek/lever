package remoteproxy

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// testRoom is a well-formed room id of the test instance.
func testRoom(n int) string {
	return fmt.Sprintf("3f2a6c1e-8b4d-4a2f-9c3e-1d2b3c4d5e6f.r%032x", n)
}

var (
	roomOpW1   = testRoom(1) // op@x and w1
	roomCW1    = testRoom(2) // c@x and w1
	roomCore   = testRoom(3) // a configured room: op@x, c@x (handle "client"), w1, w2
	roomOpW2   = testRoom(4) // op@x and w2
	roomNoBody = testRoom(9) // nobody's
)

// fakeChat is a ChatBackend modelled on the broker: each login reads the
// rooms rooms lists for it, and any other room is a 403. It records each
// call with the login it was given.
type fakeChat struct {
	mu    sync.Mutex
	calls []string
	// sendErr, histErr, readErr and roomsErr, when set, are the answers.
	sendErr, histErr, readErr, roomsErr error
	replay                              bool                  // Send answers created false
	rooms                               map[string][]ChatRoom // by login
	pages                               map[string]ChatPage   // by login + " " + room

	ff         fakeFiles // files_test.go
	events     chan ChatEvent
	end        chan struct{} // a send ends the open Events stream
	streams    atomic.Int32
	roomsCalls atomic.Int32
	// afterRooms, when set, runs in Rooms after the list is read and
	// before it is answered: a slow broker.
	afterRooms func(login string)
}

func dmRoom(id, agent, handle, login string) ChatRoom {
	return ChatRoom{ID: id, Name: "direct", Shape: "direct", CanPost: true,
		Members: []ChatMember{{Kind: "agent", Name: agent}, {Kind: "user", Handle: handle, Tier: "operator", Login: login}}}
}

func newFakeChat() *fakeChat {
	core := ChatRoom{ID: roomCore, Name: "core", Shape: "group", Source: "config", CanPost: true, Contacts: true,
		Members: []ChatMember{{Kind: "agent", Name: "w1"}, {Kind: "agent", Name: "w2"},
			{Kind: "user", Handle: "op", Tier: "operator", Login: chatOp}, {Kind: "user", Handle: "client", Tier: "contact", Login: "c@x"}}}
	cdm := dmRoom(roomCW1, "w1", "client", "c@x")
	cdm.Members[1].Tier = "contact"
	return &fakeChat{events: make(chan ChatEvent, 16), end: make(chan struct{}),
		rooms: map[string][]ChatRoom{
			chatOp: {dmRoom(roomOpW1, "w1", "op", chatOp), dmRoom(roomOpW2, "w2", "op", chatOp), core},
			"c@x":  {cdm, core},
		},
		pages: map[string]ChatPage{}}
}

func (f *fakeChat) record(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, s)
}

func (f *fakeChat) got() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// may reports whether login may read room, as the broker would decide.
func (f *fakeChat) may(login, room string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.ContainsFunc(f.rooms[login], func(r ChatRoom) bool { return r.ID == room })
}

func (f *fakeChat) setRooms(login string, rs []ChatRoom) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rooms[login] = rs
}

func (f *fakeChat) setPage(login, room string, p ChatPage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pages[login+" "+room] = p
}

var errNotAllowed = &ChatError{Status: http.StatusForbidden, Word: "not-allowed"}

func (f *fakeChat) Rooms(_ context.Context, login string) ([]ChatRoom, error) {
	f.roomsCalls.Add(1)
	f.mu.Lock()
	after := f.afterRooms
	f.mu.Unlock()
	out, err := f.readRooms(login)
	if after != nil {
		after(login)
	}
	return out, err
}

func (f *fakeChat) readRooms(login string) ([]ChatRoom, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.roomsErr != nil {
		return nil, f.roomsErr
	}
	// A deep copy: the proxy edits what it is given.
	var out []ChatRoom
	for _, r := range f.rooms[login] {
		r.Members = slices.Clone(r.Members)
		if p := f.pages[login+" "+r.ID]; len(p.Messages) > 0 {
			last := p.Messages[len(p.Messages)-1]
			r.Last, r.Unread = &last, p.Unread
		}
		out = append(out, r)
	}
	return out, nil
}

func (f *fakeChat) History(_ context.Context, login, room string, before uint64, limit int) (ChatPage, error) {
	f.record(fmt.Sprintf("history %s %s %d %d", login, room, before, limit))
	if f.histErr != nil {
		return ChatPage{}, f.histErr
	}
	if !f.may(login, room) {
		return ChatPage{}, errNotAllowed
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pages[login+" "+room], nil
}

func (f *fakeChat) Send(_ context.Context, login, room string, p ChatPost) (ChatSent, bool, error) {
	f.record(fmt.Sprintf("send %s %s %s %s %v", login, room, p.Key, p.Text, p.WholeRoom))
	f.mu.Lock()
	f.ff.sent = p.Files
	f.mu.Unlock()
	if f.sendErr != nil {
		return ChatSent{}, false, f.sendErr
	}
	if !f.may(login, room) {
		return ChatSent{}, false, errNotAllowed
	}
	return ChatSent{Message: ChatMessage{ID: "m-" + p.Key, Kind: "msg", FromKind: "user", From: "op", Mine: true, Text: p.Text, Time: t0,
		States: map[string]string{"w1": "pending"}}, Unresolved: []string{"nobody"}, Replay: f.replay}, !f.replay, nil
}

func (f *fakeChat) MarkRead(_ context.Context, login, room, id string) error {
	f.record(fmt.Sprintf("read %s %s %s", login, room, id))
	if f.readErr != nil {
		return f.readErr
	}
	if !f.may(login, room) {
		return errNotAllowed
	}
	return nil
}

func (f *fakeChat) Events(ctx context.Context, each func(ChatEvent)) error {
	f.streams.Add(1)
	each(ChatEvent{Kind: ChatEventOpen})
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-f.end:
			return io.EOF
		case ev := <-f.events:
			each(ev)
		}
	}
}

func chatAPIConfig(t *testing.T, hub *pageHub, fc *fakeChat) Config {
	t.Helper()
	cfg := chatConfig(t, hub)
	cfg.Chat = fc
	cfg.Handles = map[string]string{chatOp: "op", "c@x": "client"}
	return cfg
}

// chatPost is a browser's same-origin JSON post.
func chatPost(h http.Handler, login, target, body string, hdr ...string) *httptest.ResponseRecorder {
	req := proxyRequest("POST", target, strings.NewReader(body))
	req.Header.Set("Tailscale-User-Login", login)
	for k, v := range map[string]string{"Origin": "https://" + testServeHost, "Sec-Fetch-Site": "same-origin", "Content-Type": "application/json"} {
		req.Header.Set(k, v)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		if hdr[i+1] == "" {
			req.Header.Del(hdr[i])
		} else {
			req.Header.Set(hdr[i], hdr[i+1])
		}
	}
	rw := httptest.NewRecorder()
	h.ServeHTTP(rw, req)
	return rw
}

func roomPath(room, sub string) string { return "/lever/api/rooms/" + room + "/" + sub }

// Every room route forwards the verified login, and never a body, query or
// header value, as the login.
func TestRoomRoutesForwardTheVerifiedLogin(t *testing.T) {
	for _, login := range []string{chatOp, "c@x"} {
		fc := newFakeChat()
		h := newTestHandler(chatAPIConfig(t, newPageHub(t), fc))
		spoof := []string{"X-Lever-Login", "evil@x", "X-Forwarded-User", "evil@x", "Cookie", "login=evil@x"}
		rw := chatDo(h, login, "GET", roomPath(roomCore, "messages")+"?login=evil@x&reader=evil@x&before=9&limit=5", spoof...)
		if rw.Code != http.StatusOK {
			t.Fatalf("%s history: %d %s", login, rw.Code, rw.Body)
		}
		if rw := chatPost(h, login, roomPath(roomCore, "messages")+"?login=evil@x", `{"text":"hi","key":"k1","wholeRoom":true}`, spoof...); rw.Code != http.StatusCreated {
			t.Fatalf("%s post: %d %s", login, rw.Code, rw.Body)
		}
		if rw := chatPost(h, login, roomPath(roomCore, "read")+"?reader=evil@x", `{"id":"m1"}`, spoof...); rw.Code != http.StatusNoContent {
			t.Fatalf("%s read: %d %s", login, rw.Code, rw.Body)
		}
		// A login, a reader or a sender in the body is not a field of the
		// route: refused, and the backend never sees it.
		// The broker's snake_case flag is not the page's field either.
		for _, body := range []string{`{"text":"hi","key":"k2","login":"evil@x"}`, `{"text":"hi","key":"k2","from":"evil@x"}`, `{"text":"hi","key":"k2","to":["w2"]}`,
			`{"text":"hi","key":"k2","whole_room":true}`} {
			if rw := chatPost(h, login, roomPath(roomCore, "messages"), body); rw.Code != http.StatusBadRequest {
				t.Errorf("%s post %s: %d, want 400", login, body, rw.Code)
			}
		}
		if rw := chatPost(h, login, roomPath(roomCore, "read"), `{"id":"m1","login":"evil@x"}`); rw.Code != http.StatusBadRequest {
			t.Errorf("%s read with a login: %d, want 400", login, rw.Code)
		}
		want := []string{
			fmt.Sprintf("history %s %s 9 5", login, roomCore),
			fmt.Sprintf("send %s %s k1 hi true", login, roomCore),
			fmt.Sprintf("read %s %s m1", login, roomCore),
		}
		if got := fc.got(); strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("%s: backend calls\n got %q\nwant %q", login, got, want)
		}
	}
}

// A contact reading, posting to or marking a room it is not in gets the
// broker's 403 as the page's 403, the same for a room that does not exist,
// and nothing of the broker's answer passes but the fixed word.
func TestRoomRoutesRefuseARoomTheLoginIsNotIn(t *testing.T) {
	fc := newFakeChat()
	h := newTestHandler(chatAPIConfig(t, newPageHub(t), fc))
	for _, room := range []string{roomOpW1, roomOpW2, roomNoBody} {
		for _, rw := range []*httptest.ResponseRecorder{
			chatDo(h, "c@x", "GET", roomPath(room, "messages")),
			chatPost(h, "c@x", roomPath(room, "messages"), `{"text":"hi","key":"k1"}`),
			chatPost(h, "c@x", roomPath(room, "read"), `{"id":"m1"}`),
		} {
			if rw.Code != http.StatusForbidden || errorWord(rw) != "not-allowed" {
				t.Errorf("contact, room %s: %d %s, want 403 not-allowed", room, rw.Code, rw.Body)
			}
		}
	}
	// Any broker 403 reads the same, with nothing of its text.
	fc.histErr = &ChatError{Status: http.StatusForbidden, Word: "secret broker text"}
	if rw := chatDo(h, chatOp, "GET", roomPath(roomOpW1, "messages")); rw.Code != http.StatusForbidden || strings.Contains(rw.Body.String(), "secret") {
		t.Fatalf("%d %s", rw.Code, rw.Body)
	}
}

func TestChatRefusalWords(t *testing.T) {
	for _, c := range []struct {
		err    error
		status int
		word   string
	}{
		{&ChatError{Status: 400, Word: "too-long"}, 400, "too-long"},
		{&ChatError{Status: 400, Word: "bad-key"}, 400, "bad-key"},
		{&ChatError{Status: 400, Word: "unknown_mention"}, 400, "unknown_mention"},
		{&ChatError{Status: 400, Word: "<script>"}, 400, "bad-request"},
		{&ChatError{Status: 403, Word: "import-off"}, 403, "not-allowed"},
		{&ChatError{Status: 409, Word: "key-reused"}, 409, "key-reused"},
		{&ChatError{Status: 409, Word: "imported"}, 409, "conflict"},
		{&ChatError{Status: 429, Word: "rate"}, 429, "rate"},
		{&ChatError{Status: 429, Word: "<b>"}, 429, "rate"},
		{&ChatError{Status: 503, Word: "unavailable"}, 503, "unavailable"},
		{&ChatError{Status: 500, Word: "x"}, 503, "unavailable"},
		{errors.New("dial unix: no such file"), 503, "unavailable"},
	} {
		if s, w := chatRefusal(c.err); s != c.status || w != c.word {
			t.Errorf("%v: %d %s, want %d %s", c.err, s, w, c.status, c.word)
		}
	}
}

// An unknown first mention answers the room's handles, each a well-formed
// handle, and first, the token the server's rules refused, as one line, so
// the page can offer "send to the whole room?" without parsing the text.
func TestRoomPostUnknownMention(t *testing.T) {
	fc := newFakeChat()
	fc.sendErr = &ChatError{Status: 400, Word: "unknown_mention", Handles: []string{"op", "w1", "<b>", "Op@X"}}
	h := newTestHandler(chatAPIConfig(t, newPageHub(t), fc))
	for text, first := range map[string]string{
		"@ci-fixr go":                         "ci-fixr",
		"\u200d@ci-fixr restart":              "ci-fixr",
		"@ci-fixr\u202e\u202d x":              "ci-fixr",
		"@ci\u2011fixer go":                   "ci\u2011fixer",
		"@" + strings.Repeat("a", 80) + " go": strings.Repeat("a", 64),
	} {
		body, _ := json.Marshal(map[string]string{"text": text, "key": "k1"})
		rw := chatPost(h, chatOp, roomPath(roomCore, "messages"), string(body))
		var ans struct {
			Error   string   `json:"error"`
			Handles []string `json:"handles"`
			First   string   `json:"first"`
		}
		if rw.Code != 400 || json.Unmarshal(rw.Body.Bytes(), &ans) != nil || ans.Error != "unknown_mention" || strings.Join(ans.Handles, ",") != "op,w1" || ans.First != first {
			t.Errorf("%q: %d %s, want first %q", text, rw.Code, rw.Body, first)
		}
	}
	// A name the broker refused later in the text is the one quoted, and an
	// agent of another instance is listed in full.
	fc.sendErr = &ChatError{Status: 400, Word: "unknown_mention", Handles: []string{"w1", "bob@lab", "bob@far", "x@y.org"}, Name: "bob"}
	rw := chatPost(h, chatOp, roomPath(roomCore, "messages"), `{"text":"@w1 ask @bob","key":"k1"}`)
	if b := rw.Body.String(); !strings.Contains(b, `"first":"bob"`) || !strings.Contains(b, `["w1","bob@lab","bob@far"]`) {
		t.Errorf("a later name: %s", b)
	}
}

// The page's JSON is camelCase: no field of an answer the chat page or its
// room and start dialogs read, and no field of a body they send, holds an
// underscore. (The info answer and the live frames keep the names their
// plan sections list.)
func TestPageJSONIsCamelCase(t *testing.T) {
	msg := ChatMessage{ID: "m", Seq: 1, Kind: "msg", FromKind: "user", From: "op", Tier: "operator", Mine: true, To: []string{"w1"}, Text: "x",
		Time: t0, States: map[string]string{"w1": "pending"}, Imported: true}
	for name, v := range map[string]any{
		"ChatRoom": ChatRoom{ID: "r", Name: "n", Shape: "group", Source: "page", CanPost: true, CanChange: true, Contacts: true,
			Members: []ChatMember{{Kind: "user", Name: "a", Handle: "h", Tier: "operator", Login: "l", State: "running"}}, Unread: 1, Last: &msg},
		"ChatPage":       ChatPage{Messages: []ChatMessage{msg}, More: true, Read: "m", Unread: 1},
		"ChatSent":       ChatSent{Message: msg, Unresolved: []string{"x"}, Replay: true},
		"ChatPost":       ChatPost{Text: "x", Key: "k", WholeRoom: true},
		"AdminRoom":      AdminRoom{ID: "r", Name: "n", Source: "page", CanPost: true, CanChange: true, Contacts: true, Members: []AdminMember{{Kind: "user", Name: "a", Handle: "h", Tier: "t", Login: "l"}}},
		"RoomCandidates": RoomCandidates{Agents: []RoomCandidate{{Kind: "agent", Name: "a", Label: "l", Role: "worker", Handle: "h", Tier: "t", Login: "l"}}},
		"RoomCreate":     RoomCreate{Name: "n", Agents: []string{"a"}, People: []string{"p"}, Token: "t"},
		"RoomMember":     RoomMember{Agent: "a", Person: "p", Token: "t"},
		"TemplateInfo":   TemplateInfo{Name: "t", MaxInstances: 2, Instances: 1, MaxRunning: 1, Running: 1, MemorySizes: []TemplateMemory{{Name: "8GiB", Bytes: 8}}, MemoryDefault: "8GiB"},
		"SpawnBody":      SpawnBody{Template: "t", Task: "x", Label: "l", Memory: "m"},
		"SpawnResult":    SpawnResult{Name: "n", Template: "t", Label: "l", Phase: "running", Memory: "m"},
	} {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		var walk func(any)
		walk = func(x any) {
			switch x := x.(type) {
			case map[string]any:
				for k, v := range x {
					if strings.Contains(k, "_") {
						t.Errorf("%s: field %q is not camelCase", name, k)
					}
					walk(v)
				}
			case []any:
				for _, v := range x {
					walk(v)
				}
			}
		}
		var tree any
		_ = json.Unmarshal(raw, &tree)
		walk(tree)
	}
}

// 201 for a new post and 200 for a replay, both with the message, its
// recipients' states and the unresolved names.
func TestRoomPostCreatedAndReplay(t *testing.T) {
	fc := newFakeChat()
	h := newTestHandler(chatAPIConfig(t, newPageHub(t), fc))
	for _, replay := range []bool{false, true} {
		fc.replay = replay
		rw := chatPost(h, chatOp, roomPath(roomOpW1, "messages"), `{"text":"hello","key":"k1"}`)
		want := http.StatusCreated
		if replay {
			want = http.StatusOK
		}
		var s ChatSent
		if rw.Code != want || json.Unmarshal(rw.Body.Bytes(), &s) != nil || s.Message.ID != "m-k1" || !s.Message.Mine ||
			s.Message.States["w1"] != "pending" || strings.Join(s.Unresolved, ",") != "nobody" || s.Replay != replay {
			t.Fatalf("replay %v: %d %s", replay, rw.Code, rw.Body)
		}
		if ct := rw.Header().Get("Content-Type"); ct != "application/json" {
			t.Fatalf("content type %q", ct)
		}
	}
}

func TestRoomPostRefusals(t *testing.T) {
	fc := newFakeChat()
	h := newTestHandler(chatAPIConfig(t, newPageHub(t), fc))
	path := roomPath(roomOpW1, "messages")
	for _, c := range []struct {
		name, body string
		hdr        []string
		status     int
		word       string
	}{
		{"no origin", `{"text":"a","key":"k"}`, []string{"Origin", ""}, 403, "origin"},
		{"cross site", `{"text":"a","key":"k"}`, []string{"Origin", "https://evil.test"}, 403, ""},
		{"a form", `text=a`, []string{"Content-Type", "application/x-www-form-urlencoded"}, 415, "content-type"},
		{"not json", `hello`, nil, 400, "bad-request"},
		{"two objects", `{"text":"a","key":"k"}{}`, nil, 400, "bad-request"},
		{"too big", `{"text":"` + strings.Repeat("a", chatPostLimit) + `","key":"k"}`, nil, 413, "too-long"},
	} {
		rw := chatPost(h, chatOp, path, c.body, c.hdr...)
		if rw.Code != c.status || (c.word != "" && errorWord(rw) != c.word) {
			t.Errorf("%s: %d %s, want %d %s", c.name, rw.Code, rw.Body, c.status, c.word)
		}
	}
	for _, m := range []string{"PUT", "PATCH"} {
		if rw := chatDo(h, chatOp, m, path); rw.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: %d", m, rw.Code)
		}
	}
	if rw := chatDo(h, chatOp, "GET", roomPath(roomOpW1, "read")); rw.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET read: %d", rw.Code)
	}
	// A segment that is no room id, and the old conversation routes, are 404s.
	for _, p := range []string{"/lever/api/rooms/dm:w1:op@x/messages", "/lever/api/rooms/w1/messages",
		"/lever/api/rooms/" + strings.ToUpper(roomOpW1) + "/messages", "/lever/api/conversations/w1/messages"} {
		if rw := chatDo(h, chatOp, "GET", p); rw.Code != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404", p, rw.Code)
		}
	}
	for _, q := range []string{"limit=0", "limit=201", "limit=x", "before=0", "before=-1", "before=m1", "before=" + strings.Repeat("9", 30)} {
		if rw := chatDo(h, chatOp, "GET", path+"?"+q); rw.Code != http.StatusBadRequest {
			t.Errorf("?%s: %d, want 400", q, rw.Code)
		}
	}
	for _, body := range []string{`{"id":""}`, `{"id":"` + strings.Repeat("a", maxChatIDLen+1) + `"}`} {
		if rw := chatPost(h, chatOp, roomPath(roomOpW1, "read"), body); rw.Code != http.StatusBadRequest || errorWord(rw) != "bad-id" {
			t.Errorf("read %s: %d %s", body, rw.Code, rw.Body)
		}
	}
	if got := fc.got(); len(got) != 0 {
		t.Fatalf("the backend was asked: %v", got)
	}
}

// Broker refusals through the routes: a rate, a reused key, an unknown
// login's room list, each as the page's fixed word.
func TestRoomRoutesBackendRefusals(t *testing.T) {
	fc := newFakeChat()
	h := newTestHandler(chatAPIConfig(t, newPageHub(t), fc))
	for _, c := range []struct {
		err    error
		status int
		word   string
	}{
		{&ChatError{Status: 429, Word: "rate"}, 429, "rate"},
		{&ChatError{Status: 409, Word: "key-reused"}, 409, "key-reused"},
		{&ChatError{Status: 400, Word: "bad-text"}, 400, "bad-text"},
		{errors.New("broker down"), 503, "unavailable"},
	} {
		fc.sendErr = c.err
		if rw := chatPost(h, chatOp, roomPath(roomOpW1, "messages"), `{"text":"x","key":"k"}`); rw.Code != c.status || errorWord(rw) != c.word {
			t.Errorf("%v: %d %s", c.err, rw.Code, rw.Body)
		}
	}
	fc.readErr = &ChatError{Status: 400, Word: "bad-id"}
	if rw := chatPost(h, chatOp, roomPath(roomOpW1, "read"), `{"id":"m9"}`); rw.Code != 400 || errorWord(rw) != "bad-id" {
		t.Errorf("read: %d %s", rw.Code, rw.Body)
	}
	fc.roomsErr = &ChatError{Status: 403, Word: "not-allowed"}
	if rw := chatDo(h, "c@x", "GET", "/lever/api/rooms"); rw.Code != 403 || errorWord(rw) != "not-allowed" {
		t.Errorf("rooms: %d %s", rw.Code, rw.Body)
	}
}

// Scroll-back: before is the broker's sequence number, and the page holds
// the login's mark and count.
func TestRoomHistoryAnswer(t *testing.T) {
	fc := newFakeChat()
	fc.setPage(chatOp, roomOpW1, ChatPage{Messages: []ChatMessage{{ID: "m1", Seq: 7, Kind: "msg", FromKind: "agent", From: "w1", Text: "hello", Time: t0}},
		More: true, Read: "m1", Unread: 500})
	h := newTestHandler(chatAPIConfig(t, newPageHub(t), fc))
	rw := chatDo(h, chatOp, "GET", roomPath(roomOpW1, "messages")+"?before=8&limit=50")
	var page ChatPage
	if rw.Code != http.StatusOK || json.Unmarshal(rw.Body.Bytes(), &page) != nil {
		t.Fatalf("%d %s", rw.Code, rw.Body)
	}
	if !page.More || page.Read != "m1" || page.Unread != 99 || len(page.Messages) != 1 || page.Messages[0].Seq != 7 {
		t.Fatalf("page %s", rw.Body)
	}
	if got := fc.got(); got[0] != "history "+chatOp+" "+roomOpW1+" 8 50" {
		t.Fatalf("calls %v", got)
	}
	if rw := chatDo(h, chatOp, "GET", roomPath(roomOpW2, "messages")); !strings.Contains(rw.Body.String(), `"messages":[]`) {
		t.Fatalf("an empty page: %s", rw.Body)
	}
}

// The room list: an operator reads logins, a contact never; agent members
// carry their state; counts are bounded; a room with a bad id is dropped.
func TestRoomsList(t *testing.T) {
	fc := newFakeChat()
	rs, _ := fc.Rooms(context.Background(), chatOp)
	rs[0].Unread = 500
	rs = append(rs, ChatRoom{ID: "dm:w1:op@x", Name: "x", Shape: "direct"})
	fc.setRooms(chatOp, rs)
	h := newTestHandler(chatAPIConfig(t, newPageHub(t), fc))
	list := func(login string) []ChatRoom {
		t.Helper()
		rw := chatDo(h, login, "GET", "/lever/api/rooms")
		var ans struct{ Rooms []ChatRoom }
		if rw.Code != 200 || json.Unmarshal(rw.Body.Bytes(), &ans) != nil {
			t.Fatalf("%s: %d %s", login, rw.Code, rw.Body)
		}
		return ans.Rooms
	}
	op := list(chatOp)
	if len(op) != 3 || op[0].Unread != 99 || op[0].Members[1].Login != chatOp || op[0].Members[0].State != "running" {
		t.Fatalf("operator rooms %+v", op)
	}
	c := list("c@x")
	if len(c) != 2 || c[1].ID != roomCore || !c[1].Contacts {
		t.Fatalf("contact rooms %+v", c)
	}
	for _, r := range c {
		for _, m := range r.Members {
			if m.Login != "" {
				t.Fatalf("a contact read a login: %+v", m)
			}
		}
	}
	fc.roomsErr = &ChatError{Status: 503, Word: "unavailable"}
	if rw := chatDo(h, chatOp, "GET", "/lever/api/rooms"); rw.Code != 503 {
		t.Fatalf("a down broker: %d", rw.Code)
	}
}

// TestContactAnswersHoldNoOtherLogin walks the whole JSON of every answer
// a contact gets on the chat routes and fails on any login but its own,
// even when the backend (wrongly) hands the proxy one in a member.
func TestContactAnswersHoldNoOtherLogin(t *testing.T) {
	fc := newFakeChat()
	fc.setPage("c@x", roomCore, ChatPage{Messages: []ChatMessage{
		{ID: "m1", Seq: 1, Kind: "msg", FromKind: "user", From: "op", Tier: "operator", To: []string{"client"}, Text: "hi", Time: t0},
		{ID: "m2", Seq: 2, Kind: "system", FromKind: "system", Text: "op added client", Time: t0},
	}})
	h := newTestHandler(chatAPIConfig(t, newPageHub(t), fc))
	answers := map[string]*httptest.ResponseRecorder{
		"rooms":   chatDo(h, "c@x", "GET", "/lever/api/rooms"),
		"history": chatDo(h, "c@x", "GET", roomPath(roomCore, "messages")),
		"post":    chatPost(h, "c@x", roomPath(roomCore, "messages"), `{"text":"hi @op","key":"k1"}`),
		"agents":  chatDo(h, "c@x", "GET", chatAgentsPath),
		"refused": chatDo(h, "c@x", "GET", roomPath(roomOpW1, "messages")),
	}
	for name, rw := range answers {
		var v any
		if json.Unmarshal(rw.Body.Bytes(), &v) != nil {
			t.Fatalf("%s: %d %s", name, rw.Code, rw.Body)
		}
		walkStrings(v, func(s string) {
			if strings.Contains(s, "@") && s != "c@x" && !strings.HasPrefix(s, "hi @") {
				t.Errorf("%s: a login reached a contact: %q", name, s)
			}
		})
	}
}

func walkStrings(v any, f func(string)) {
	switch x := v.(type) {
	case string:
		f(x)
	case []any:
		for _, e := range x {
			walkStrings(e, f)
		}
	case map[string]any:
		for k, e := range x {
			f(k)
			walkStrings(e, f)
		}
	}
}

// Without a backend every room route answers 503.
func TestRoomRoutesWithoutABackend(t *testing.T) {
	h := newTestHandler(chatConfig(t, newPageHub(t)))
	for _, rw := range []*httptest.ResponseRecorder{
		chatDo(h, chatOp, "GET", "/lever/api/rooms"),
		chatDo(h, chatOp, "GET", roomPath(roomOpW1, "messages")),
		chatPost(h, chatOp, roomPath(roomOpW1, "messages"), `{"text":"hi","key":"k1"}`),
		chatPost(h, chatOp, roomPath(roomOpW1, "read"), `{"id":"m1"}`),
		chatDo(h, chatOp, "GET", chatEventsPath),
	} {
		if rw.Code != http.StatusServiceUnavailable {
			t.Errorf("%d %s, want 503", rw.Code, rw.Body)
		}
	}
}

// TestHubRoutesAre404: nothing outside /lever/ is served, for any login or
// method; a hub chat route, a hub event stream and the hub console are 404s
// answered by the proxy itself.
func TestHubRoutesAre404(t *testing.T) {
	h := newTestHandler(chatAPIConfig(t, nil, newFakeChat()))
	paths := []string{
		"/api/v1/chat/conversations/dm:agent:x:user:y/messages", "/api/v1/chat/dms", "/api/v1/messages",
		"/api/v1/agents/a1/message", "/api/v1/agents/a1/pty", "/api/v1/conduit", "/api/v1/auth/tokens",
		"/events?sub=user.u-op.chat.>", "/events", "/agents", "/auth/login", "/auth/callback/x", "/assets/x.js",
		"/favicon.svg", "/healthz",
	}
	for _, login := range []string{chatOp, "c@x"} {
		for _, p := range paths {
			for _, m := range []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"} {
				if rw := chatDo(h, login, m, p, "Origin", "https://"+testServeHost); rw.Code != http.StatusNotFound {
					t.Errorf("%s %s %s: %d, want 404", login, m, p, rw.Code)
				}
			}
		}
	}
}

// eventsStream opens /lever/api/events as login on a real server and
// returns its lines as they come.
func eventsStream(t *testing.T, srv *httptest.Server, login string) (<-chan string, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+chatEventsPath, nil)
	req.Host = testServeHost
	req.Header.Set("Tailscale-User-Login", login)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("events: %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	lines := make(chan string, 64)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			if sc.Text() != "" {
				lines <- sc.Text()
			}
		}
	}()
	return lines, func() { cancel(); resp.Body.Close() }
}

func nextLine(t *testing.T, lines <-chan string, what string) string {
	t.Helper()
	select {
	case l, ok := <-lines:
		if !ok {
			t.Fatalf("%s: the stream closed", what)
		}
		return l
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: no line", what)
	}
	return ""
}

// nextEvent is the next event of a stream, as "update <room>" or "reload".
func nextEvent(t *testing.T, lines <-chan string, what string) string {
	t.Helper()
	ev := nextLine(t, lines, what)
	data := nextLine(t, lines, what+" data")
	switch ev {
	case "event: reload":
		return "reload"
	case "event: update":
		var d struct{ Room string }
		if err := json.Unmarshal([]byte(strings.TrimPrefix(data, "data: ")), &d); err != nil {
			t.Fatalf("%s: %q", what, data)
		}
		return "update " + d.Room
	}
	t.Fatalf("%s: %q %q", what, ev, data)
	return ""
}

type chatEventsEnv struct {
	fc  *fakeChat
	g   *gate
	srv *httptest.Server
	rev *revocation
}

func startChatEvents(t *testing.T) *chatEventsEnv {
	t.Helper()
	e := &chatEventsEnv{fc: newFakeChat(), rev: &revocation{}}
	cfg := chatAPIConfig(t, newPageHub(t), e.fc)
	cfg.LoginCurrent = e.rev.current
	e.g = newTestHandler(cfg).(*gate)
	e.g.revokeEvery = 20 * time.Millisecond
	e.g.events.backoffMin, e.g.events.backoffMax = 10*time.Millisecond, 20*time.Millisecond
	e.srv = httptest.NewServer(e.g)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { RunChatEvents(ctx, e.g); close(done) }()
	t.Cleanup(func() { cancel(); <-done; e.srv.Close() })
	eventually(t, "the backend stream", func() bool { return e.fc.streams.Load() == 1 })
	return e
}

// subscribed waits for n logins with an open stream and, for each login
// that is no operator, its room list read.
func (e *chatEventsEnv) subscribed(t *testing.T, n int) {
	t.Helper()
	eventually(t, "the subscribers", func() bool {
		e.g.events.mu.Lock()
		defer e.g.events.mu.Unlock()
		if len(e.g.events.subs) != n {
			return false
		}
		for _, ls := range e.g.events.subs {
			if !ls.operator && (ls.rooms == nil || ls.loading) {
				return false
			}
		}
		return true
	})
}

// An event reaches only logins that may read its room: an operator every
// room, a contact only its own rooms. It names the room; text never.
func TestChatEventsOnlyRoomsTheLoginMayRead(t *testing.T) {
	e := startChatEvents(t)
	op, closeOp := eventsStream(t, e.srv, chatOp)
	defer closeOp()
	c, closeC := eventsStream(t, e.srv, "c@x")
	defer closeC()
	e.subscribed(t, 2)
	e.fc.events <- ChatEvent{Kind: ChatEventMessage, Room: roomOpW1, ID: "m1", FromKind: "agent"}
	e.fc.events <- ChatEvent{Kind: ChatEventRead, Room: roomNoBody, ID: "m2", FromKind: "user", Login: chatOp}
	e.fc.events <- ChatEvent{Kind: ChatEventMessage, Room: "dm:w1:op@x", ID: "m3"} // no room id: dropped
	// Another person's mark, and the delivery of an agent's message, in a
	// room the contact reads: not the contact's.
	e.fc.events <- ChatEvent{Kind: ChatEventRead, Room: roomCore, ID: "m4", FromKind: "user", Login: chatOp}
	e.fc.events <- ChatEvent{Kind: ChatEventDelivery, Room: roomCore, ID: "m5"}
	e.fc.events <- ChatEvent{Kind: ChatEventDelivery, Room: roomCore, ID: "m6", Login: "C@x"}
	if got := nextEvent(t, op, "operator 1"); got != "update "+roomOpW1 {
		t.Fatalf("operator got %q", got)
	}
	if got := nextEvent(t, op, "operator 2"); got != "update "+roomNoBody {
		t.Fatalf("operator got %q", got)
	}
	for i := range 3 {
		if got := nextEvent(t, op, fmt.Sprint("operator ", 3+i)); got != "update "+roomCore {
			t.Fatalf("operator got %q", got)
		}
	}
	// The stream is in order: an event of a room the contact may not read
	// would come before this one.
	if got := nextEvent(t, c, "contact"); got != "update "+roomCore {
		t.Fatalf("the contact got %q, an event of a room it is not in", got)
	}
}

// A contact removed from a room gets no further event of it: the broker
// writes a system line after every change of members, which is held back
// and makes the proxy read the list again; then a reload, and only the new
// list's rooms.
func TestChatEventsFollowAChangedRoomList(t *testing.T) {
	e := startChatEvents(t)
	c, closeC := eventsStream(t, e.srv, "c@x")
	defer closeC()
	e.subscribed(t, 1)
	// The contact leaves core and joins the operator's room with w2 (a
	// page room, say); the broker's system line follows the change.
	cdm, _ := e.fc.Rooms(context.Background(), "c@x")
	e.fc.setRooms("c@x", []ChatRoom{cdm[0], {ID: roomOpW2, Shape: "group"}})
	e.fc.events <- ChatEvent{Kind: ChatEventMessage, Room: roomCore, ID: "m1", FromKind: "system"}
	if got := nextEvent(t, c, "the reload"); got != "reload" {
		t.Fatalf("got %q, want a reload and not the system line", got)
	}
	e.fc.events <- ChatEvent{Kind: ChatEventMessage, Room: roomCore, ID: "m2", FromKind: "user"}
	e.fc.events <- ChatEvent{Kind: ChatEventMessage, Room: roomOpW2, ID: "m3", FromKind: "user"}
	if got := nextEvent(t, c, "the new room"); got != "update "+roomOpW2 {
		t.Fatalf("got %q: the removed room's event reached the contact", got)
	}
}

// Without a system line, an old list is read again at the first event
// after roomsTTL; that event is filtered by the old list.
func TestChatEventsReadAnOldListAgain(t *testing.T) {
	e := startChatEvents(t)
	e.g.events.mu.Lock()
	e.g.events.ttl = 50 * time.Millisecond
	e.g.events.mu.Unlock()
	c, closeC := eventsStream(t, e.srv, "c@x")
	defer closeC()
	e.subscribed(t, 1)
	cdm, _ := e.fc.Rooms(context.Background(), "c@x")
	e.fc.setRooms("c@x", []ChatRoom{cdm[0], {ID: roomOpW2, Shape: "group"}})
	time.Sleep(60 * time.Millisecond)
	e.fc.events <- ChatEvent{Kind: ChatEventMessage, Room: roomOpW2, ID: "m1", FromKind: "user"}
	if got := nextEvent(t, c, "the reload"); got != "reload" {
		t.Fatalf("got %q, want a reload", got)
	}
	e.fc.events <- ChatEvent{Kind: ChatEventMessage, Room: roomOpW2, ID: "m2", FromKind: "user"}
	if got := nextEvent(t, c, "the new room"); got != "update "+roomOpW2 {
		t.Fatalf("got %q", got)
	}
}

// A list read that started before a newer list was taken never overwrites
// it.
func TestChatEventsKeepTheNewerList(t *testing.T) {
	ev := newChatEvents()
	release := make(chan struct{})
	ev.listRooms = func(context.Context, string) ([]string, error) { <-release; return []string{roomCore}, nil }
	now := t0
	ev.now = func() time.Time { return now }
	_, cancel := ev.subscribe("c@x", false) // starts a read at t0
	defer cancel()
	now = t0.Add(time.Second)
	ev.setRooms("c@x", []string{roomCW1}, now)
	close(release)
	eventually(t, "the read", func() bool {
		ev.mu.Lock()
		defer ev.mu.Unlock()
		return !ev.subs["c@x"].loading
	})
	ev.mu.Lock()
	defer ev.mu.Unlock()
	if r := ev.subs["c@x"].rooms; !r[roomCW1] || r[roomCore] {
		t.Fatalf("rooms %v: the older read overwrote the newer list", r)
	}
}

// The page's own room list is the stream's list too: a changed list sends
// a reload at once.
func TestChatEventsTakeTheRoomList(t *testing.T) {
	e := startChatEvents(t)
	c, closeC := eventsStream(t, e.srv, "c@x")
	defer closeC()
	e.subscribed(t, 1)
	calls := e.fc.roomsCalls.Load()
	cdm, _ := e.fc.Rooms(context.Background(), "c@x")
	e.fc.setRooms("c@x", cdm[:1])
	if rw := chatDo(e.g, "c@x", "GET", "/lever/api/rooms"); rw.Code != 200 {
		t.Fatal(rw.Code)
	}
	if got := nextEvent(t, c, "reload"); got != "reload" {
		t.Fatalf("got %q", got)
	}
	e.fc.events <- ChatEvent{Kind: ChatEventMessage, Room: roomCore, ID: "m1", FromKind: "user"}
	e.fc.events <- ChatEvent{Kind: ChatEventMessage, Room: roomCW1, ID: "m2", FromKind: "agent"}
	if got := nextEvent(t, c, "own room"); got != "update "+roomCW1 {
		t.Fatalf("got %q", got)
	}
	if n := e.fc.roomsCalls.Load() - calls; n != 2 { // the test's own read and the page's
		t.Fatalf("%d room list reads, want none past the page's", n-2)
	}
}

// Without a room list (the broker down) a contact gets no room event, and a
// reload once the list is read.
func TestChatEventsHoldBackUntilTheListIsRead(t *testing.T) {
	e := startChatEvents(t)
	e.fc.mu.Lock()
	e.fc.roomsErr = errors.New("broker down")
	e.fc.mu.Unlock()
	c, closeC := eventsStream(t, e.srv, "c@x")
	defer closeC()
	eventually(t, "the subscriber", func() bool {
		e.g.events.mu.Lock()
		defer e.g.events.mu.Unlock()
		ls := e.g.events.subs["c@x"]
		return ls != nil && !ls.loading
	})
	e.fc.mu.Lock()
	e.fc.roomsErr = nil
	e.fc.mu.Unlock()
	e.fc.events <- ChatEvent{Kind: ChatEventMessage, Room: roomCore, ID: "m1", FromKind: "user"}
	if got := nextEvent(t, c, "reload"); got != "reload" {
		t.Fatalf("got %q, want a reload, not the held-back event", got)
	}
}

// The backend stream's end, and its return, reach every browser as reload.
func TestChatEventsReloadAfterTheStreamEnds(t *testing.T) {
	e := startChatEvents(t)
	op, closeOp := eventsStream(t, e.srv, chatOp)
	defer closeOp()
	e.subscribed(t, 1)
	e.fc.end <- struct{}{}
	if l := nextLine(t, op, "reload"); l != "event: reload" {
		t.Fatalf("got %q", l)
	}
	eventually(t, "the reconnect", func() bool { return e.fc.streams.Load() == 2 })
}

// Each stream that opened starts the wait before the next over: many
// restarts of the broker in a row never add up to a long one.
func TestChatEventsReconnectSoonAfterEachRestart(t *testing.T) {
	fc, e := newFakeChat(), newChatEvents()
	e.backoffMin, e.backoffMax = time.Millisecond, time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.run(ctx, fc); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	// Doubled each time, the last waits would be 16 s and more.
	for i := range 16 {
		eventually(t, "a new stream", func() bool { return fc.streams.Load() == int32(i+1) })
		fc.end <- struct{}{}
	}
}

// A revoked login's stream closes.
func TestChatEventsRevokedLoginStreamCloses(t *testing.T) {
	e := startChatEvents(t)
	op, closeOp := eventsStream(t, e.srv, chatOp)
	defer closeOp()
	e.rev.revoke(chatOp)
	deadline := time.After(5 * time.Second)
	for {
		select {
		case _, ok := <-op:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatal("the stream outlived the revocation")
		}
	}
}

func TestChatEventsKeepAlive(t *testing.T) {
	e := startChatEvents(t)
	e.g.eventsEvery = 20 * time.Millisecond
	op, closeOp := eventsStream(t, e.srv, chatOp)
	defer closeOp()
	if l := nextLine(t, op, "keep-alive"); !strings.HasPrefix(l, ":") {
		t.Fatalf("got %q", l)
	}
}

func TestChatEventsFanOutBounds(t *testing.T) {
	ev := newChatEvents()
	ch, cancel := ev.subscribe("a@x", true)
	defer cancel()
	for i := range chatSubBuffer + 5 {
		ev.publish(ChatEvent{Kind: ChatEventMessage, Room: roomCore, ID: fmt.Sprint(i)})
	}
	var last ChatEvent
	for range chatSubBuffer {
		last = <-ch
	}
	if last.Kind != ChatEventReload {
		t.Fatalf("an overflowing subscriber's last event is %+v, want a reload", last)
	}
	if ch, _ := ev.subscribe("", true); ch != nil {
		t.Fatal("an empty login subscribed")
	}
	for range maxChatSubsPerLogin {
		ev.subscribe("b@x", false)
	}
	if ch, _ := ev.subscribe("B@X", false); ch != nil {
		t.Fatal("a login went past its subscriber bound")
	}
	// Without a source of room lists a login that is no operator gets no
	// room event.
	c, cancelC := ev.subscribe("c@x", false)
	defer cancelC()
	ev.publish(ChatEvent{Kind: ChatEventMessage, Room: roomCore, ID: "x"})
	select {
	case got := <-c:
		t.Fatalf("got %+v", got)
	default:
	}
}

// quiet asserts the stream sends nothing for a while.
func quiet(t *testing.T, lines <-chan string, what string) {
	t.Helper()
	select {
	case l := <-lines:
		t.Fatalf("%s: got %q", what, l)
	case <-time.After(150 * time.Millisecond):
	}
}

// settledList waits until login's list is read and no hold is left.
func (e *chatEventsEnv) settledList(t *testing.T, login string) {
	t.Helper()
	eventually(t, "the list read", func() bool {
		e.g.events.mu.Lock()
		defer e.g.events.mu.Unlock()
		ls := e.g.events.subs[login]
		return ls != nil && ls.rooms != nil && !ls.loading && ls.holdSince.IsZero()
	})
}

// A page's room list read that started before a refresh, and answers after
// it, is not stamped fresh: the refresh's newer list stands.
func TestChatEventsSlowRoomListIsNotFresh(t *testing.T) {
	e := startChatEvents(t)
	c, closeC := eventsStream(t, e.srv, "c@x")
	defer closeC()
	e.subscribed(t, 1)
	entered, release := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	e.fc.mu.Lock()
	e.fc.afterRooms = func(string) {
		if first.CompareAndSwap(false, true) {
			close(entered)
			<-release
		}
	}
	e.fc.mu.Unlock()
	done := make(chan int)
	go func() { done <- chatDo(e.g, "c@x", "GET", "/lever/api/rooms").Code }()
	<-entered // the page's read holds the old list: core and the dm
	cdm, _ := e.fc.readRooms("c@x")
	e.fc.setRooms("c@x", cdm[:1]) // the contact leaves core
	e.fc.events <- ChatEvent{Kind: ChatEventMessage, Room: roomCore, ID: "m1", FromKind: "system"}
	if got := nextEvent(t, c, "the reload"); got != "reload" {
		t.Fatalf("got %q", got)
	}
	e.settledList(t, "c@x")
	close(release)
	if code := <-done; code != 200 {
		t.Fatal(code)
	}
	e.fc.events <- ChatEvent{Kind: ChatEventMessage, Room: roomCore, ID: "m2", FromKind: "user"}
	e.fc.events <- ChatEvent{Kind: ChatEventMessage, Room: roomCW1, ID: "m3", FromKind: "user"}
	if got := nextEvent(t, c, "own room"); got != "update "+roomCW1 {
		t.Fatalf("got %q: the slow, older list was taken", got)
	}
}

// After a system line nothing passes until a list read after it is taken:
// not even an event of a room in the old list.
func TestChatEventsHoldAfterASystemLine(t *testing.T) {
	e := startChatEvents(t)
	c, closeC := eventsStream(t, e.srv, "c@x")
	defer closeC()
	e.subscribed(t, 1)
	release := make(chan struct{})
	e.fc.mu.Lock()
	e.fc.afterRooms = func(string) { <-release }
	e.fc.mu.Unlock()
	e.fc.events <- ChatEvent{Kind: ChatEventMessage, Room: roomCore, ID: "m1", FromKind: "system"}
	e.fc.events <- ChatEvent{Kind: ChatEventMessage, Room: roomCW1, ID: "m2", FromKind: "user"}
	quiet(t, c, "while the list is read")
	close(release)
	if got := nextEvent(t, c, "the reload"); got != "reload" {
		t.Fatalf("got %q", got)
	}
	e.settledList(t, "c@x")
	e.fc.events <- ChatEvent{Kind: ChatEventMessage, Room: roomCW1, ID: "m3", FromKind: "user"}
	if got := nextEvent(t, c, "own room"); got != "update "+roomCW1 {
		t.Fatalf("got %q", got)
	}
}

// A system line of a room the contact is in neither before nor after, with
// its list unchanged, gives it nothing: no reload, so no timing of other
// rooms' changes.
func TestChatEventsOtherRoomsSystemLineIsSilent(t *testing.T) {
	e := startChatEvents(t)
	c, closeC := eventsStream(t, e.srv, "c@x")
	defer closeC()
	e.subscribed(t, 1)
	calls := e.fc.roomsCalls.Load()
	e.fc.events <- ChatEvent{Kind: ChatEventMessage, Room: roomOpW1, ID: "m1", FromKind: "system"}
	eventually(t, "the list read again", func() bool { return e.fc.roomsCalls.Load() > calls })
	e.settledList(t, "c@x")
	e.fc.events <- ChatEvent{Kind: ChatEventMessage, Room: roomNoBody, ID: "m2", FromKind: "user"}
	e.fc.events <- ChatEvent{Kind: ChatEventMessage, Room: roomCW1, ID: "m3", FromKind: "user"}
	if got := nextEvent(t, c, "own room"); got != "update "+roomCW1 {
		t.Fatalf("got %q, want no reload for another room's change", got)
	}
}

// A list older than roomsTTL whose read fails holds every event; a later
// read that succeeds sends a reload for the held event of an own room.
func TestChatEventsHoldAStaleListAfterAFailedRead(t *testing.T) {
	ev := newChatEvents()
	var fail atomic.Bool
	ev.listRooms = func(context.Context, string) ([]string, error) {
		if fail.Load() {
			return nil, errors.New("broker down")
		}
		return []string{roomCW1}, nil
	}
	var mu sync.Mutex
	now := t0
	ev.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	idle := func() {
		eventually(t, "the read", func() bool {
			ev.mu.Lock()
			defer ev.mu.Unlock()
			return !ev.subs["c@x"].loading
		})
	}
	ch, cancel := ev.subscribe("c@x", false)
	defer cancel()
	idle()
	fail.Store(true)
	mu.Lock()
	now = now.Add(roomsTTL)
	mu.Unlock()
	ev.publish(ChatEvent{Kind: ChatEventMessage, Room: roomCW1, ID: "m1", FromKind: "user"})
	idle()
	ev.publish(ChatEvent{Kind: ChatEventMessage, Room: roomCW1, ID: "m2", FromKind: "user"})
	idle()
	select {
	case got := <-ch:
		t.Fatalf("a stale list passed %+v", got)
	default:
	}
	fail.Store(false)
	ev.publish(ChatEvent{Kind: ChatEventMessage, Room: roomCW1, ID: "m3", FromKind: "user"})
	idle()
	select {
	case got := <-ch:
		if got.Kind != ChatEventReload {
			t.Fatalf("got %+v, want a reload", got)
		}
	default:
		t.Fatal("no reload after the list was read")
	}
}
