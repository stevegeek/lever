package host

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/remoteproxy"
	"github.com/stevegeek/lever/internal/state"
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

// fakeRooms answers the rooms route: op@x (an operator) sees the room of
// two of w1 and c@x with logins; c@x sees its own room without them.
func fakeRooms(w http.ResponseWriter, r *http.Request) {
	members := []broker.ChatMember{{Kind: "agent", Name: "w1"}, {Kind: "user", Handle: "c", Tier: "contact"}}
	login := r.URL.Query().Get("login")
	switch login {
	case "op@x":
		members[1].Login = "c@x"
		_ = json.NewEncoder(w).Encode(broker.ChatRoomsResponse{Rooms: []broker.ChatRoom{
			{ID: "room-c", Kind: "dm", Members: members},
			{ID: "room-op", Kind: "dm", CanPost: true, Unread: 3, Members: []broker.ChatMember{{Kind: "agent", Name: "w1"}, {Kind: "user", Login: "op@x"}},
				Last: &broker.ChatMessage{ID: "m7", FromKind: "agent", From: "w1", Time: chatT0}},
			{ID: "room-core", Kind: "room", CanPost: true, Members: members},
		}})
	case "c@x":
		_ = json.NewEncoder(w).Encode(broker.ChatRoomsResponse{Rooms: []broker.ChatRoom{{ID: "room-c", Kind: "dm", CanPost: true, Members: members}}})
	default:
		w.Header().Set(broker.ReasonHeader, broker.ReasonChatUnavailable)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}
}

func TestRemoteChatSend(t *testing.T) {
	var mu sync.Mutex
	var got []broker.ChatSendRequest
	c, _ := chatSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == broker.PathOperatorChatRooms {
			fakeRooms(w, r)
			return
		}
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
		case "agent":
			// Not the person's message: never shown as sent.
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(broker.ChatSendResponse{Message: broker.ChatMessage{ID: "x", FromKind: "agent", From: "w1", Text: "no", Time: chatT0}})
			return
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(broker.ChatSendResponse{Message: broker.ChatMessage{ID: "m1", FromKind: "user", Mine: true, Text: req.Text,
			Time: chatT0, Tier: "contact", States: map[string]string{"w1": "queued"}}})
	}))
	ctx := context.Background()
	m, created, err := c.Send(ctx, "c@x", "w1", "k1", "hello")
	want := remoteproxy.ChatMessage{ID: "m1", Dir: "in", Text: "hello", Time: chatT0, Delivery: "pending"}
	if err != nil || !created || m != want {
		t.Fatalf("send: %+v %v %v", m, created, err)
	}
	if m, created, err := c.Send(ctx, "c@x", "w1", "replay", "hello"); err != nil || created || m.ID != "m1" {
		t.Fatalf("replay: %+v %v %v", m, created, err)
	}
	var ce *remoteproxy.ChatError
	if _, _, err := c.Send(ctx, "c@x", "w1", "taken", "hello"); !errors.As(err, &ce) || ce.Status != http.StatusConflict || ce.Word != "key-reused" {
		t.Fatalf("refusal: %v", err)
	}
	if _, _, err := c.Send(ctx, "c@x", "w1", "agent", "hello"); err == nil {
		t.Fatal("an agent's message passed as the person's post")
	}
	if _, _, err := c.Send(ctx, "c@x", "w9", "k2", "hello"); !errors.As(err, &ce) || ce.Status != http.StatusForbidden {
		t.Fatalf("no room with w9: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if got[0] != (broker.ChatSendRequest{Login: "c@x", Room: "room-c", Text: "hello", Key: "k1"}) {
		t.Fatalf("request %+v", got[0])
	}
}

func TestRemoteChatHistory(t *testing.T) {
	var query string
	c, _ := chatSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == broker.PathOperatorChatRooms {
			fakeRooms(w, r)
			return
		}
		if r.URL.Path != broker.PathOperatorChatHistory || r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		query = r.URL.RawQuery
		_ = json.NewEncoder(w).Encode(broker.ChatHistoryResponse{More: true, Messages: []broker.ChatMessage{
			{ID: "m1", FromKind: "user", Text: "hi", Time: chatT0, Tier: "contact", States: map[string]string{"w1": "failed"}},
			{ID: "m2", FromKind: "agent", From: "w1", Text: "hello", Time: chatT0.Add(time.Minute)},
			{ID: "m3", FromKind: "system", Text: "odd", Time: chatT0},
			{ID: "", FromKind: "agent", Text: "no id", Time: chatT0},
			{ID: "m4", FromKind: "user", Text: "old", Time: chatT0.Add(-time.Hour), Imported: true},
			{ID: "m5", FromKind: "user", Text: "delivered", Time: chatT0, States: map[string]string{"w1": "delivered"}},
		}})
	}))
	// An operator reads the contact's room by the login the rooms list
	// names.
	page, err := c.History(context.Background(), "op@x", "c@x", "w1", "", 50)
	if err != nil {
		t.Fatal(err)
	}
	if query != "limit=50&login=op%40x&room=room-c" {
		t.Fatalf("query %q", query)
	}
	want := remoteproxy.ChatPage{More: true, Messages: []remoteproxy.ChatMessage{
		{ID: "m1", Dir: "in", Text: "hi", Time: chatT0, Delivery: "failed"},
		{ID: "m2", Dir: "out", Text: "hello", Time: chatT0.Add(time.Minute)},
		{ID: "m4", Dir: "in", Text: "old", Time: chatT0.Add(-time.Hour), Imported: true},
		{ID: "m5", Dir: "in", Text: "delivered", Time: chatT0, Delivery: "ok"},
	}}
	if !reflect.DeepEqual(page, want) {
		t.Fatalf("page\n got %+v\nwant %+v", page, want)
	}
	// A page before the newest is not carried yet: empty, no more.
	query = ""
	if p, err := c.History(context.Background(), "c@x", "c@x", "w1", "m1", 0); err != nil || len(p.Messages) != 0 || p.More || query != "" {
		t.Fatalf("before: %+v %v %q", p, err, query)
	}
	var ce *remoteproxy.ChatError
	if _, err := c.History(context.Background(), "c@x", "c@x", "w9", "", 0); !errors.As(err, &ce) || ce.Status != http.StatusForbidden || ce.Word != "not-allowed" {
		t.Fatalf("refusal: %v", err)
	}
}

func TestRemoteChatMarkReadAndSummary(t *testing.T) {
	var read broker.ChatReadRequest
	c, _ := chatSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == broker.PathOperatorChatRooms:
			fakeRooms(w, r)
		case r.URL.Path == broker.PathOperatorChatRead && r.Method == http.MethodPost:
			_ = json.NewDecoder(r.Body).Decode(&read)
			if read.ID == "bad" {
				w.Header().Set(broker.ReasonHeader, broker.ReasonChatBadID)
				http.Error(w, "no such message", http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	ctx := context.Background()
	if err := c.MarkRead(ctx, "c@x", "w1", "m7"); err != nil || read != (broker.ChatReadRequest{Login: "c@x", Room: "room-c", ID: "m7"}) {
		t.Fatalf("read: %v %+v", err, read)
	}
	var ce *remoteproxy.ChatError
	if err := c.MarkRead(ctx, "c@x", "w1", "bad"); !errors.As(err, &ce) || ce.Status != http.StatusBadRequest || ce.Word != "bad-id" {
		t.Fatalf("read refusal: %v", err)
	}
	// Only the rooms of two the login is a member of.
	sum, err := c.Summary(ctx, "op@x")
	want := map[string]remoteproxy.ChatAgentSummary{"w1": {Unread: 3, LastOther: chatT0, LastID: "m7"}}
	if err != nil || !reflect.DeepEqual(sum, want) {
		t.Fatalf("summary %+v %v", sum, err)
	}
	if _, err := c.Summary(ctx, "x@x"); !errors.As(err, &ce) || ce.Status != http.StatusServiceUnavailable {
		t.Fatalf("summary refusal: %v", err)
	}
}

// The ndjson stream: open first, then each event of a room the client can
// name (from a rooms list it read), pings and unknown, broken or unnamed
// lines skipped, and the stream's end returned.
func TestRemoteChatEvents(t *testing.T) {
	c, _ := chatSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == broker.PathOperatorChatRooms {
			fakeRooms(w, r)
			return
		}
		if r.URL.Path != broker.PathOperatorChatEvents {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		for _, l := range []string{
			`{"kind":"ping"}`,
			`{"kind":"message","room":"room-c","id":"m1","from_kind":"agent"}`,
			`not json`,
			`{"kind":"message","room":"room-c","id":"m2","from_kind":"user"}`,
			`{"kind":"other","room":"room-c"}`,
			`{"kind":"read","room":"room-op","id":"m3","from_kind":"user"}`,
			`{"kind":"delivery","room":"room-unknown","id":"m2"}`,
			`{"kind":"delivery","room":"room-c","id":"m2"}`,
		} {
			_, _ = io.WriteString(w, l+"\n")
		}
	}))
	if _, err := c.Summary(context.Background(), "op@x"); err != nil {
		t.Fatal(err)
	}
	var got []remoteproxy.ChatEvent
	err := c.Events(context.Background(), func(e remoteproxy.ChatEvent) { got = append(got, e) })
	if !errors.Is(err, io.EOF) {
		t.Fatalf("end: %v", err)
	}
	want := []remoteproxy.ChatEvent{
		{Kind: "open"},
		{Kind: "message", Login: "c@x", Agent: "w1", ID: "m1", FromAgent: true},
		{Kind: "message", Login: "c@x", Agent: "w1", ID: "m2"},
		{Kind: "read", Login: "op@x", Agent: "w1", ID: "m3"},
		{Kind: "delivery", Login: "c@x", Agent: "w1", ID: "m2"},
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
	if _, err := c.Summary(context.Background(), "op@x"); err == nil || strings.Contains(err.Error(), "ChatError") {
		t.Fatalf("no broker: %v", err)
	}
	var ce *remoteproxy.ChatError
	if _, err := c.Summary(context.Background(), "op@x"); errors.As(err, &ce) {
		t.Fatalf("an unreachable broker read as a refusal: %v", err)
	}
}
