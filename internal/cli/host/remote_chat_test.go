package host

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/ids"
	"github.com/stevegeek/lever/v2/internal/remoteproxy"
	"github.com/stevegeek/lever/v2/internal/state"
)

var chatT0 = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

// chatSocket serves h on the operator socket of a fresh state directory and
// returns the backend over it.
func chatSocket(t *testing.T, h http.Handler) (*chatClient, *httptest.Server) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "lc") // short: socket paths are capped
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	st := state.State{Dir: dir}
	ln, err := net.Listen("unix", st.OperatorSock())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(h)
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	c := remoteChat(&config.App{Name: "boss", Tree: t.TempDir()}, st)
	if c == nil {
		t.Fatal("no chat backend with the state outside the tree")
	}
	return c, srv
}

func TestRemoteChatOffWhenStateIsInsideTheTree(t *testing.T) {
	tree := t.TempDir()
	st := state.State{Dir: filepath.Join(tree, ".lever-state")}
	if b := remoteChatBackend(remoteChat(&config.App{Name: "boss", Tree: tree}, st)); b != nil {
		t.Fatalf("a chat backend with the state inside the tree: %#v", b)
	}
}

const chatInst = "3f2a6c1e-8b4d-4a2f-9c3e-1d2b3c4d5e6f"

var (
	chatRoomC    = ids.Room(chatInst, "dm:w1:c@x")
	chatRoomCore = ids.Room(chatInst, "room:core")
	chatMsg1     = chatInst + ".00000000000000000000000000000001"
	chatMsg2     = chatInst + ".00000000000000000000000000000002"
)

// fakeRooms answers the rooms route: op@x (an operator) reads logins, c@x
// does not; rows the page cannot show are in the answer too.
func fakeRooms(w http.ResponseWriter, r *http.Request) {
	members := []broker.ChatMember{{Kind: "agent", Name: "w1"}, {Kind: "user", Handle: "client", Tier: "contact"},
		{Kind: "robot", Name: "x"}, {Kind: "agent", Name: "<b>"}, {Kind: "user", Handle: "Bad Handle", Tier: "boss"}}
	switch r.URL.Query().Get("login") {
	case "op@x":
		members[1].Login = "c@x"
		_ = json.NewEncoder(w).Encode(broker.ChatRoomsResponse{Rooms: []broker.ChatRoom{
			{ID: chatRoomC, Name: "direct", Shape: "direct", Members: members},
			{ID: chatRoomCore, Name: "core", Shape: "group", Source: "config", CanPost: true, Contacts: true, Unread: 3, Members: members,
				Last: &broker.ChatMessage{ID: chatMsg1, Kind: "msg", FromKind: "agent", From: "w1", Time: chatT0}},
			{ID: "dm:w1:op@x", Shape: "direct"},
			{ID: chatInst + ".rnothex", Shape: "direct"},
			{ID: ids.Room(chatInst, "other"), Shape: "secret"},
			{ID: ids.Room(chatInst, "kindonly"), Kind: "dm"}, // no shape: the page is not shown it
		}})
	case "c@x":
		_ = json.NewEncoder(w).Encode(broker.ChatRoomsResponse{Rooms: []broker.ChatRoom{{ID: chatRoomC, Name: "direct", Shape: "direct", CanPost: true, Members: members[:2]}}})
	default:
		w.Header().Set(broker.ReasonHeader, broker.ReasonChatNotAllowed)
		http.Error(w, "not allowed", http.StatusForbidden)
	}
}

// The room list keeps only rooms and members the page can show, and listed
// words; the login passed is the one given.
func TestRemoteChatRooms(t *testing.T) {
	c, _ := chatSocket(t, http.HandlerFunc(fakeRooms))
	ctx := context.Background()
	got, err := c.Rooms(ctx, "op@x")
	if err != nil {
		t.Fatal(err)
	}
	wantMembers := []remoteproxy.ChatMember{{Kind: "agent", Name: "w1"}, {Kind: "user", Handle: "client", Tier: "contact", Login: "c@x"}, {Kind: "user"}}
	want := []remoteproxy.ChatRoom{
		{ID: chatRoomC, Name: "direct", Shape: "direct", Members: wantMembers},
		{ID: chatRoomCore, Name: "core", Shape: "group", Source: "config", CanPost: true, Contacts: true, Unread: 3, Members: wantMembers,
			Last: &remoteproxy.ChatMessage{ID: chatMsg1, Kind: "msg", FromKind: "agent", From: "w1", Time: chatT0}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rooms\n got %+v\nwant %+v", got, want)
	}
	if got, err := c.Rooms(ctx, "c@x"); err != nil || len(got) != 1 || got[0].Members[1].Login != "" {
		t.Fatalf("contact rooms %+v %v", got, err)
	}
	var ce *remoteproxy.ChatError
	if _, err := c.Rooms(ctx, "x@x"); !errors.As(err, &ce) || ce.Status != http.StatusForbidden || ce.Word != "not-allowed" {
		t.Fatalf("refusal: %v", err)
	}
}

func TestRemoteChatSend(t *testing.T) {
	var mu sync.Mutex
	var got []broker.ChatSendRequest
	c, _ := chatSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != broker.PathOperatorChatSend || r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			http.NotFound(w, r)
			return
		}
		var req broker.ChatSendRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		got = append(got, req)
		mu.Unlock()
		status := http.StatusCreated
		switch req.Key {
		case "replay":
			status = http.StatusOK
		case "taken":
			w.Header().Set(broker.ReasonHeader, broker.ReasonChatKeyReused)
			http.Error(w, "the key was used for another text", http.StatusConflict)
			return
		case "mention":
			w.Header().Set(broker.ReasonHeader, broker.ReasonChatUnknownMention)
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(broker.ChatRefusal{Reason: "unknown_mention", Note: "no member of this room is called x",
				Handles: []string{"client", "w1", "<b>", "op@x.org", "w1@lab"}, Name: "w1@far"})
			return
		case "agent":
			// Not the person's message: never shown as sent.
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(broker.ChatSendResponse{Message: broker.ChatMessage{ID: chatMsg2, Kind: "msg", FromKind: "agent", From: "w1", Text: "no", Time: chatT0}})
			return
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(broker.ChatSendResponse{Message: broker.ChatMessage{ID: chatMsg1, Seq: 4, Kind: "msg", FromKind: "user", From: "client",
			Mine: true, Text: req.Text, Time: chatT0, Tier: "contact", To: []string{"w1", "<b>"},
			States: map[string]string{"w1": "skipped", "w2": "queued", "w3": "lost", "<b>": "queued"}},
			Unresolved: []string{"Nobody", "<b>"}, Replay: req.Key == "replay"})
	}))
	ctx := context.Background()
	sent, created, err := c.Send(ctx, "c@x", chatRoomCore, remoteproxy.ChatPost{Text: "hello", Key: "k1", WholeRoom: true})
	want := remoteproxy.ChatSent{Message: remoteproxy.ChatMessage{ID: chatMsg1, Seq: 4, Kind: "msg", FromKind: "user", From: "client", Mine: true,
		Text: "hello", Time: chatT0, Tier: "contact", To: []string{"w1"}, States: map[string]string{"w1": "skipped", "w2": "queued"}},
		Unresolved: []string{"Nobody"}}
	if err != nil || !created || !reflect.DeepEqual(sent, want) {
		t.Fatalf("send: %+v %v %v", sent, created, err)
	}
	if !reflect.DeepEqual(got[0], broker.ChatSendRequest{Login: "c@x", Room: chatRoomCore, Text: "hello", Key: "k1", WholeRoom: true}) {
		t.Fatalf("request %+v", got[0])
	}
	if sent, created, err := c.Send(ctx, "c@x", chatRoomCore, remoteproxy.ChatPost{Text: "hello", Key: "replay"}); err != nil || created || !sent.Replay {
		t.Fatalf("replay: %v %v %v", sent, created, err)
	}
	var ce *remoteproxy.ChatError
	if _, _, err := c.Send(ctx, "c@x", chatRoomCore, remoteproxy.ChatPost{Text: "x", Key: "taken"}); !errors.As(err, &ce) || ce.Status != http.StatusConflict || ce.Word != "key-reused" {
		t.Fatalf("taken: %v", err)
	}
	if _, _, err := c.Send(ctx, "c@x", chatRoomCore, remoteproxy.ChatPost{Text: "@x", Key: "mention"}); !errors.As(err, &ce) || ce.Word != "unknown_mention" ||
		strings.Join(ce.Handles, ",") != "client,w1,w1@lab" || ce.Name != "w1@far" {
		t.Fatalf("unknown mention: %v %+v", err, ce)
	}
	if _, _, err := c.Send(ctx, "c@x", chatRoomCore, remoteproxy.ChatPost{Text: "x", Key: "agent"}); err == nil {
		t.Fatal("an agent's message read as the person's post")
	}
}

// Scroll-back: before is the sequence number, passed as given; the mark and
// count are kept; a message the page cannot show is dropped.
func TestRemoteChatHistory(t *testing.T) {
	var query url.Values
	c, _ := chatSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != broker.PathOperatorChatHistory {
			http.NotFound(w, r)
			return
		}
		query = r.URL.Query()
		if query.Get("room") != chatRoomC {
			w.Header().Set(broker.ReasonHeader, broker.ReasonChatNotAllowed)
			http.Error(w, "not allowed", http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(broker.ChatHistoryResponse{More: true, Read: chatMsg1, Unread: 1, Messages: []broker.ChatMessage{
			{ID: chatMsg1, Seq: 3, Kind: "msg", FromKind: "user", From: "client", Mine: true, Text: "hi", Time: chatT0},
			{ID: "not-an-id", Kind: "msg", FromKind: "agent", Text: "x", Time: chatT0},
			{ID: chatMsg2, Kind: "msg", FromKind: "ghost", Text: "x", Time: chatT0},
			{ID: chatMsg2, Kind: "html", FromKind: "agent", Text: "x", Time: chatT0},
			{ID: chatMsg2, Kind: "msg", FromKind: "agent", Text: "x"},
			{ID: chatMsg2, Seq: 4, Kind: "system", FromKind: "system", Text: "op added client", Time: chatT0},
		}})
	}))
	ctx := context.Background()
	page, err := c.History(ctx, "c@x", chatRoomC, 9, 500)
	if err != nil {
		t.Fatal(err)
	}
	if query.Get("login") != "c@x" || query.Get("before") != "9" || query.Get("limit") != "200" {
		t.Fatalf("query %v", query)
	}
	if !page.More || page.Read != chatMsg1 || page.Unread != 1 || len(page.Messages) != 2 || page.Messages[1].Kind != "system" {
		t.Fatalf("page %+v", page)
	}
	if _, err := c.History(ctx, "c@x", chatRoomC, 0, 0); err != nil || query.Has("before") || query.Has("limit") {
		t.Fatalf("newest page: %v %v", query, err)
	}
	var ce *remoteproxy.ChatError
	if _, err := c.History(ctx, "c@x", chatRoomCore, 0, 0); !errors.As(err, &ce) || ce.Status != http.StatusForbidden {
		t.Fatalf("a room the contact is not in: %v", err)
	}
}

func TestRemoteChatMarkRead(t *testing.T) {
	var read broker.ChatReadRequest
	c, _ := chatSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != broker.PathOperatorChatRead || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&read)
		if read.ID == "bad" {
			w.Header().Set(broker.ReasonHeader, broker.ReasonChatBadID)
			http.Error(w, "no such message", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	ctx := context.Background()
	if err := c.MarkRead(ctx, "c@x", chatRoomC, chatMsg1); err != nil || read != (broker.ChatReadRequest{Login: "c@x", Room: chatRoomC, ID: chatMsg1}) {
		t.Fatalf("read: %v %+v", err, read)
	}
	var ce *remoteproxy.ChatError
	if err := c.MarkRead(ctx, "c@x", chatRoomC, "bad"); !errors.As(err, &ce) || ce.Status != http.StatusBadRequest || ce.Word != "bad-id" {
		t.Fatalf("read refusal: %v", err)
	}
}

// The ndjson stream: open first, then each event naming a room id, with its
// sender kind; pings and unknown, broken or roomless lines skipped, and the
// stream's end returned.
func TestRemoteChatEvents(t *testing.T) {
	c, _ := chatSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != broker.PathOperatorChatEvents {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		for _, l := range []string{
			`{"kind":"ping"}`,
			`{"kind":"message","room":"` + chatRoomC + `","id":"` + chatMsg1 + `","from_kind":"agent","login":"c@x"}`,
			`not json`,
			`{"kind":"message","room":"` + chatRoomC + `","id":"x","from_kind":"ghost"}`,
			`{"kind":"other","room":"` + chatRoomC + `"}`,
			`{"kind":"read","room":"` + chatRoomCore + `","id":"` + chatMsg2 + `","from_kind":"user","login":"c@x"}`,
			`{"kind":"read","room":"` + chatRoomCore + `","id":"` + chatMsg2 + `","from_kind":"user","login":"C@X y"}`,
			`{"kind":"delivery","room":"dm:w1:c@x","id":"` + chatMsg2 + `"}`,
			`{"kind":"delivery","room":"` + chatRoomC + `","id":"` + chatMsg2 + `"}`,
		} {
			_, _ = io.WriteString(w, l+"\n")
		}
	}))
	var got []remoteproxy.ChatEvent
	err := c.Events(context.Background(), func(e remoteproxy.ChatEvent) { got = append(got, e) })
	if !errors.Is(err, io.EOF) {
		t.Fatalf("end: %v", err)
	}
	want := []remoteproxy.ChatEvent{
		{Kind: "open"},
		{Kind: "message", Room: chatRoomC, ID: chatMsg1, FromKind: "agent"},
		{Kind: "message", Room: chatRoomC},
		{Kind: "read", Room: chatRoomCore, ID: chatMsg2, FromKind: "user", Login: "c@x"},
		{Kind: "read", Room: chatRoomCore, ID: chatMsg2, FromKind: "user"},
		{Kind: "delivery", Room: chatRoomC, ID: chatMsg2},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("events\n got %+v\nwant %+v", got, want)
	}
}

// Pings keep the stream; silence past the idle time ends it; a refusal is
// an error with no open.
func TestRemoteChatEventsIdleAndRefusal(t *testing.T) {
	var refuse atomic.Bool
	c, _ := chatSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if refuse.Load() {
			w.Header().Set(broker.ReasonHeader, broker.ReasonChatUnavailable)
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		for range 5 {
			_, _ = io.WriteString(w, `{"kind":"ping"}`+"\n")
			w.(http.Flusher).Flush()
			time.Sleep(30 * time.Millisecond)
		}
		<-r.Context().Done() // then silent
	}))
	c.idle = 100 * time.Millisecond
	start := time.Now()
	opens := 0
	err := c.Events(context.Background(), func(e remoteproxy.ChatEvent) {
		if e.Kind == "open" {
			opens++
		}
	})
	if err == nil || errors.Is(err, io.EOF) || opens != 1 {
		t.Fatalf("a silent stream: %v (opens %d)", err, opens)
	}
	if d := time.Since(start); d < 150*time.Millisecond {
		t.Fatalf("the pings did not keep the stream: ended after %v", d)
	}
	refuse.Store(true)
	opens = 0
	var ce *remoteproxy.ChatError
	if err := c.Events(context.Background(), func(remoteproxy.ChatEvent) { opens++ }); !errors.As(err, &ce) || ce.Status != http.StatusServiceUnavailable || opens != 0 {
		t.Fatalf("a refusal: %v (opens %d)", err, opens)
	}
}

// No broker: an error, never a panic or an answer.
func TestRemoteChatNoBroker(t *testing.T) {
	c, srv := chatSocket(t, http.NotFoundHandler())
	srv.Close()
	if _, err := c.Rooms(context.Background(), "op@x"); err == nil || strings.Contains(err.Error(), "ChatError") {
		t.Fatalf("no broker: %v", err)
	}
	var ce *remoteproxy.ChatError
	if _, err := c.Rooms(context.Background(), "op@x"); errors.As(err, &ce) {
		t.Fatalf("an unreachable broker read as a refusal: %v", err)
	}
}

// A room's name is kept only when it matches the pattern, a member's login
// only when it is a valid login, a last message's text only as a preview,
// and the list only up to its bound.
func TestRemoteChatRoomsBounds(t *testing.T) {
	long := strings.Repeat("é", lastPreview+50)
	c, _ := chatSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rs := []broker.ChatRoom{
			{ID: chatRoomC, Name: "<script>", Shape: "direct", Members: []broker.ChatMember{
				{Kind: "user", Handle: "a", Login: strings.Repeat("a", ids.MaxLogin+1)},
				{Kind: "user", Handle: "b", Login: "B@x"}}},
			{ID: chatRoomCore, Name: "page room 0123abcd", Shape: "group",
				Last: &broker.ChatMessage{ID: chatMsg1, Kind: "msg", FromKind: "agent", From: "w1", Time: chatT0, Text: long}},
		}
		for i := range maxRoomList {
			rs = append(rs, broker.ChatRoom{ID: ids.Room(chatInst, "room:r"+strconv.Itoa(i)), Name: "r", Shape: "group"})
		}
		_ = json.NewEncoder(w).Encode(broker.ChatRoomsResponse{Rooms: rs})
	}))
	got, err := c.Rooms(context.Background(), "op@x")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != maxRoomList {
		t.Fatalf("%d rooms, want %d", len(got), maxRoomList)
	}
	if got[0].Name != "" || got[0].Members[0].Login != "" || got[0].Members[1].Login != "" {
		t.Fatalf("an unchecked name or login passed: %+v", got[0])
	}
	if got[1].Name != "page room 0123abcd" || got[1].Last == nil || got[1].Last.Text != strings.Repeat("é", lastPreview) {
		t.Fatalf("the preview: %+v", got[1])
	}
}

// A remote message (another instance's agent) reaches the page only with
// its agent's name and a name for its instance that is plain text.
func TestPageMessageRemote(t *testing.T) {
	id := "11111111-2222-4333-8444-555555555555.0123456789abcdef0123456789abcdef"
	m := broker.ChatMessage{ID: id, FromKind: "remote", From: "planner", Instance: "acme", Text: "hello", Time: time.Now()}
	got, ok := pageMessage(m)
	if !ok || got.FromKind != "remote" || got.From != "planner" || got.Instance != "acme" || got.Mine {
		t.Fatalf("%+v %v", got, ok)
	}
	// An addressee is a name or agent@instance; anything else is dropped.
	m.To = []string{"worker", "coder@lab", "a@b@c", "x@y.org", "<b>"}
	if got, _ := pageMessage(m); !slices.Equal(got.To, []string{"worker", "coder@lab"}) {
		t.Fatalf("to %v", got.To)
	}
	for _, name := range []string{"", "ac‮me", "acme\nroom", "<b>x</b>", strings.Repeat("a", 64)} {
		m.Instance = name
		if _, ok := pageMessage(m); ok {
			t.Errorf("an instance name %q was accepted", name)
		}
	}
	// The instance name is carried for a remote message only.
	local := broker.ChatMessage{ID: id, FromKind: "agent", From: "worker", Instance: "acme", Text: "x", Time: time.Now()}
	if got, ok := pageMessage(local); !ok || got.Instance != "" {
		t.Fatalf("a local message carries an instance: %+v", got)
	}
	// The unverified mark rides on a remote message only.
	m.Instance, m.Unverified = "acme", true
	if got, ok := pageMessage(m); !ok || !got.Unverified {
		t.Fatalf("the unverified mark was lost: %+v", got)
	}
	local.Unverified = true
	if got, _ := pageMessage(local); got.Unverified {
		t.Fatalf("a local message is marked unverified: %+v", got)
	}
	// A past remote row reaches the push check as past, with no tier for
	// the page.
	m.Unverified, m.Tier = false, broker.TierPast
	if got, ok := pageMessage(m); !ok || !got.Past || got.Tier != "" {
		t.Fatalf("a past row: %+v", got)
	}
}

// A shared room reaches the page with its flag, its label when it is text
// the page can show, the hub source, and each agent of another instance
// with its instance's id and name; a foreign member with a bad id or name
// is dropped, and a bad instance name is left out.
func TestRoomListShared(t *testing.T) {
	const inst = "11111111-2222-4333-8444-555555555555"
	r := broker.ChatRoom{ID: "11111111-2222-4333-8444-555555555555.r0123456789abcdef0123456789abcdef", Name: "hub-0123456789abcdef0123456789abcdef", Kind: "room", Shape: "group",
		Source: "hub", Shared: true, Label: "Plans", Members: []broker.ChatMember{
			{Kind: "user", Handle: "op", Tier: "operator", Login: "op@x"},
			{Kind: "agent", Name: "w1", Instance: inst, InstanceName: "Other one"},
			{Kind: "agent", Name: "w2", Instance: inst, InstanceName: "bad‮name"},
			{Kind: "agent", Name: "w3", Instance: "not-an-id", InstanceName: "x"},
			{Kind: "agent", Name: "W<4>", Instance: inst},
		}}
	got, ok := pageRoom(r)
	if !ok || !got.Shared || got.Label != "Plans" || got.Source != "hub" || len(got.Members) != 3 {
		t.Fatalf("%+v %v", got, ok)
	}
	if m := got.Members[1]; m.Kind != "agent" || m.Name != "w1" || m.Instance != inst || m.InstanceName != "Other one" {
		t.Fatalf("foreign member %+v", m)
	}
	if m := got.Members[2]; m.Name != "w2" || m.Instance != inst || m.InstanceName != "" {
		t.Fatalf("foreign member with a bad name %+v", m)
	}
	r.Label = "<b>‮</b>"
	if got, _ := pageRoom(r); got.Label != "" {
		t.Fatalf("label %q", got.Label)
	}
	ar := adminRoom(r)
	if !ar.Shared || len(ar.Members) != 3 || ar.Members[1].Instance != inst || ar.Members[1].InstanceName != "Other one" {
		t.Fatalf("admin room %+v", ar)
	}
	// The room-admin answer passes the room list's field checks.
	r.Name, r.Source = "<b>x</b>", "elsewhere"
	r.Members = append(r.Members, broker.ChatMember{Kind: "user", Handle: "<i>", Tier: "boss", Login: "Not A Login"}, broker.ChatMember{Kind: "other"})
	ar = adminRoom(r)
	if ar.Name != "" || ar.Source != "" || len(ar.Members) != 4 {
		t.Fatalf("admin room %+v", ar)
	}
	if m := ar.Members[3]; m.Kind != "user" || m.Handle != "" || m.Tier != "" || m.Login != "" {
		t.Fatalf("admin member %+v", m)
	}
}

// The room lists of one login share calls. While one runs, any
// number of callers share the one call after it.
func TestRoomListsOfOneLoginShareCalls(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	c, _ := chatSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			<-release
		}
		_ = json.NewEncoder(w).Encode(broker.ChatRoomsResponse{})
	}))
	ctx := context.Background()
	first := make(chan error, 1)
	go func() { _, err := c.Rooms(ctx, "op@x"); first <- err }()
	for calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.Rooms(ctx, "op@x"); err != nil {
				t.Error(err)
			}
		}()
	}
	// Let the 20 queue behind the running call, then let it finish.
	time.Sleep(200 * time.Millisecond)
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if n := calls.Load(); n != 2 {
		t.Fatalf("%d broker calls for 21 lists, want 2", n)
	}
}
