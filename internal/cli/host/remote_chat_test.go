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
	"github.com/stevegeek/lever/internal/msgstore"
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
		case "agent":
			// Not the person's message: never shown as sent.
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(msgstore.Message{ID: "x", From: "agent:w1", Text: "no", Time: chatT0})
			return
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(msgstore.Message{ID: "m1", Room: "dm:w1:op@x", From: "user:op@x", Text: req.Text,
			Time: chatT0, Tier: "operator", Key: req.Key, Delivery: msgstore.DeliveryPending})
	}))
	ctx := context.Background()
	m, created, err := c.Send(ctx, "op@x", "w1", "k1", "hello")
	want := remoteproxy.ChatMessage{ID: "m1", Dir: "in", Text: "hello", Time: chatT0, Delivery: "pending"}
	if err != nil || !created || m != want {
		t.Fatalf("send: %+v %v %v", m, created, err)
	}
	if m, created, err := c.Send(ctx, "op@x", "w1", "replay", "hello"); err != nil || created || m.ID != "m1" {
		t.Fatalf("replay: %+v %v %v", m, created, err)
	}
	var ce *remoteproxy.ChatError
	if _, _, err := c.Send(ctx, "op@x", "w1", "taken", "hello"); !errors.As(err, &ce) || ce.Status != http.StatusConflict || ce.Word != "key-reused" {
		t.Fatalf("refusal: %v", err)
	}
	if _, _, err := c.Send(ctx, "op@x", "w1", "agent", "hello"); err == nil {
		t.Fatal("an agent's message passed as the person's post")
	}
	mu.Lock()
	defer mu.Unlock()
	if got[0] != (broker.ChatSendRequest{Login: "op@x", Agent: "w1", Text: "hello", Key: "k1"}) {
		t.Fatalf("request %+v", got[0])
	}
}

func TestRemoteChatHistory(t *testing.T) {
	var query string
	c, _ := chatSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != broker.PathOperatorChatHistory || r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		query = r.URL.RawQuery
		if r.URL.Query().Get("agent") == "w9" {
			w.Header().Set(broker.ReasonHeader, broker.ReasonChatNotAllowed)
			http.Error(w, "not allowed", http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(broker.ChatHistoryResponse{More: true, Read: "m2", Unread: []string{"m2"}, Messages: []msgstore.Message{
			{ID: "m1", From: "user:c@x", Text: "hi", Time: chatT0, Key: "k", Delivery: msgstore.DeliveryFailed, Tier: "contact"},
			{ID: "m2", From: "agent:w1", Text: "hello", Time: chatT0.Add(time.Minute), Delivery: msgstore.DeliveryOK},
			{ID: "m3", From: "system", Text: "odd", Time: chatT0},
			{ID: "", From: "agent:w1", Text: "no id", Time: chatT0},
			{ID: "m4", From: "user:c@x", Text: "old", Time: chatT0.Add(-time.Hour), Imported: true, Delivery: msgstore.DeliveryPending},
			{ID: "m5", From: "user:c@x", Text: "odd word", Time: chatT0, Delivery: "maybe"},
		}})
	}))
	page, err := c.History(context.Background(), "op@x", "c@x", "w1", "m9", 50)
	if err != nil {
		t.Fatal(err)
	}
	if query != "agent=w1&before=m9&limit=50&login=c%40x&reader=op%40x" {
		t.Fatalf("query %q", query)
	}
	want := remoteproxy.ChatPage{More: true, Unread: []string{"m2"}, Messages: []remoteproxy.ChatMessage{
		{ID: "m1", Dir: "in", Text: "hi", Time: chatT0, Delivery: "failed"},
		{ID: "m2", Dir: "out", Text: "hello", Time: chatT0.Add(time.Minute)},
		{ID: "m4", Dir: "in", Text: "old", Time: chatT0.Add(-time.Hour), Imported: true},
		{ID: "m5", Dir: "in", Text: "odd word", Time: chatT0},
	}}
	if !reflect.DeepEqual(page, want) {
		t.Fatalf("page\n got %+v\nwant %+v", page, want)
	}
	if _, err := c.History(context.Background(), "c@x", "c@x", "w1", "", 0); err != nil || query != "agent=w1&login=c%40x&reader=c%40x" {
		t.Fatalf("no before or limit: %q %v", query, err)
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
		case r.URL.Path == broker.PathOperatorChatRead && r.Method == http.MethodPost:
			_ = json.NewDecoder(r.Body).Decode(&read)
			if read.ID == "bad" {
				w.Header().Set(broker.ReasonHeader, broker.ReasonChatBadID)
				http.Error(w, "no such message", http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == broker.PathOperatorChatSummary && r.Method == http.MethodGet:
			switch r.URL.Query().Get("login") {
			case "op@x":
				_, _ = io.WriteString(w, `{"agents":{"boss":{"unread":0},"w1":{"unread":3,"last_other":{"id":"m7","time":"2026-12-01T10:00:00Z"}},"w2":{"unread":-4}}}`)
			case "empty@x":
				_, _ = io.WriteString(w, `{}`)
			default:
				w.Header().Set(broker.ReasonHeader, broker.ReasonChatUnavailable)
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	ctx := context.Background()
	if err := c.MarkRead(ctx, "op@x", "w1", "m7"); err != nil || read != (broker.ChatReadRequest{Login: "op@x", Agent: "w1", ID: "m7"}) {
		t.Fatalf("read: %v %+v", err, read)
	}
	var ce *remoteproxy.ChatError
	if err := c.MarkRead(ctx, "op@x", "w1", "bad"); !errors.As(err, &ce) || ce.Status != http.StatusBadRequest || ce.Word != "bad-id" {
		t.Fatalf("read refusal: %v", err)
	}
	sum, err := c.Summary(ctx, "op@x")
	want := map[string]remoteproxy.ChatAgentSummary{"boss": {}, "w1": {Unread: 3, LastOther: chatT0, LastID: "m7"}, "w2": {}}
	if err != nil || !reflect.DeepEqual(sum, want) {
		t.Fatalf("summary %+v %v", sum, err)
	}
	if _, err := c.Summary(ctx, "empty@x"); err == nil {
		t.Fatal("a summary with no agents list passed")
	}
	if _, err := c.Summary(ctx, "c@x"); !errors.As(err, &ce) || ce.Status != http.StatusServiceUnavailable {
		t.Fatalf("summary refusal: %v", err)
	}
}

// Imported and Import: the import sends each row's side, text and time
// only; a room already imported is a 409 ChatError.
func TestRemoteChatImport(t *testing.T) {
	var got broker.ChatImportRequest
	c, _ := chatSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == broker.PathOperatorChatImport && r.Method == http.MethodGet:
			if r.URL.Query().Get("login") == "op@x" {
				_, _ = io.WriteString(w, `{"agents":["w1"]}`)
				return
			}
			_, _ = io.WriteString(w, `{}`)
		case r.URL.Path == broker.PathOperatorChatImport && r.Method == http.MethodPost:
			_ = json.NewDecoder(r.Body).Decode(&got)
			if got.Agent == "w2" {
				w.Header().Set(broker.ReasonHeader, broker.ReasonChatImported)
				http.Error(w, "already", http.StatusConflict)
				return
			}
			_, _ = io.WriteString(w, `{"imported":2}`)
		default:
			http.NotFound(w, r)
		}
	}))
	ctx := context.Background()
	if done, err := c.Imported(ctx, "op@x"); err != nil || !reflect.DeepEqual(done, []string{"w1"}) {
		t.Fatalf("imported %v %v", done, err)
	}
	if _, err := c.Imported(ctx, "c@x"); err == nil {
		t.Fatal("an answer with no agents list passed")
	}
	rows := []remoteproxy.ChatMessage{{ID: "x", Dir: "in", Text: "q", Time: chatT0, Delivery: "ok"}, {Dir: "out", Text: "a", Time: chatT0}}
	if err := c.Import(ctx, "op@x", "w1", rows); err != nil {
		t.Fatal(err)
	}
	want := broker.ChatImportRequest{Login: "op@x", Agent: "w1", Messages: []msgstore.Message{
		{From: "user", Text: "q", Time: chatT0}, {From: "agent", Text: "a", Time: chatT0}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("import request %+v", got)
	}
	var ce *remoteproxy.ChatError
	if err := c.Import(ctx, "op@x", "w2", nil); !errors.As(err, &ce) || ce.Status != http.StatusConflict {
		t.Fatalf("second import: %v", err)
	}
}

// Operators always import; contacts only while agent messages are off.
func TestRemoteImportLogins(t *testing.T) {
	app := &config.App{Remote: config.Remote{Enabled: true, AllowedUsers: []config.RemoteUser{
		{Login: "op@x"}, {Login: "c@x", Tier: config.TierContact, Agents: []string{"w1"}}}}}
	if got := remoteImportLogins(app); !reflect.DeepEqual(got, []string{"op@x", "c@x"}) {
		t.Fatalf("agent messages off: %v", got)
	}
	app.Remote.AgentMessages.Enabled = true
	if got := remoteImportLogins(app); !reflect.DeepEqual(got, []string{"op@x"}) {
		t.Fatalf("agent messages on: %v", got)
	}
}

// The ndjson stream: open first, then each event, pings and unknown or
// broken lines skipped, and the stream's end returned.
func TestRemoteChatEvents(t *testing.T) {
	c, _ := chatSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != broker.PathOperatorChatEvents {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		for _, l := range []string{
			`{"kind":"ping"}`,
			`{"kind":"message","room":"dm:w1:c@x","login":"c@x","agent":"w1","id":"m1","from":"agent:w1"}`,
			`not json`,
			`{"kind":"message","room":"dm:w1:c@x","login":"c@x","agent":"w1","id":"m2","from":"user:c@x"}`,
			`{"kind":"other","login":"c@x","agent":"w1"}`,
			`{"kind":"read","room":"dm:w2:op@x","login":"op@x","agent":"w2","id":"m3","from":"user:op@x"}`,
			`{"kind":"delivery","room":"dm:w1:c@x","login":"","agent":"w1","id":"m2"}`,
			`{"kind":"delivery","room":"dm:w1:c@x","login":"c@x","agent":"w1","id":"m2"}`,
			`{"kind":"import","room":"dm:w1:c@x","login":"c@x","agent":"w1"}`,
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
		{Kind: "message", Login: "c@x", Agent: "w1", ID: "m1", FromAgent: true},
		{Kind: "message", Login: "c@x", Agent: "w1", ID: "m2"},
		{Kind: "read", Login: "op@x", Agent: "w2", ID: "m3"},
		{Kind: "delivery", Login: "c@x", Agent: "w1", ID: "m2"},
		{Kind: "import", Login: "c@x", Agent: "w1"},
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
