package host

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/hubimport"
	"github.com/stevegeek/lever/internal/state"
)

// The done mark: absent, written once (0600, in a 0700 chat directory),
// and a second write is no error.
func TestChatImportDoneMark(t *testing.T) {
	st := state.State{Dir: t.TempDir()}
	if done, err := chatImportDone(st); done || err != nil {
		t.Fatalf("done = %v, %v", done, err)
	}
	if err := markChatImportDone(st); err != nil {
		t.Fatal(err)
	}
	if err := markChatImportDone(st); err != nil {
		t.Fatalf("second mark: %v", err)
	}
	if done, err := chatImportDone(st); !done || err != nil {
		t.Fatalf("done = %v, %v", done, err)
	}
	fi, err := os.Stat(st.HubImportDone())
	di, _ := os.Stat(st.ChatDir())
	if err != nil || fi.Mode().Perm() != 0o600 || di.Mode().Perm() != 0o700 || filepath.Dir(st.HubImportDone()) != st.ChatDir() {
		t.Fatalf("mark %v %v, dir %v", fi.Mode(), err, di.Mode())
	}
}

// A pre-release build's message store is named in one line and left as
// it is: not read, moved or deleted.
func TestStage1StoreNotice(t *testing.T) {
	st := state.State{Dir: t.TempDir()}
	if msg := stage1StoreNotice(st); msg != "" {
		t.Fatalf("notice with no store: %q", msg)
	}
	room := filepath.Join(st.MsgStore(), "0123")
	if err := os.MkdirAll(room, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(room, "log.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	msg := stage1StoreNotice(st)
	if !strings.Contains(msg, st.MsgStore()) || !strings.Contains(msg, "not shown") || strings.Count(msg, "\n") != 0 {
		t.Fatalf("notice = %q", msg)
	}
	if b, err := os.ReadFile(filepath.Join(room, "log.jsonl")); err != nil || string(b) != "{}\n" {
		t.Fatalf("the store changed: %q %v", b, err)
	}
}

// Operators are imported always; contacts only while agent messages are
// off.
func TestChatImportLogins(t *testing.T) {
	app := &config.App{Remote: config.Remote{Enabled: true, AllowedUsers: []config.RemoteUser{
		{Login: "op@x"}, {Login: "c@x", Tier: config.TierContact},
	}}}
	if got := chatImportLogins(app); !slices.Equal(got, []string{"op@x", "c@x"}) {
		t.Fatalf("agent messages off: %v", got)
	}
	app.Remote.AgentMessages.Enabled = true
	if got := chatImportLogins(app); !slices.Equal(got, []string{"op@x"}) {
		t.Fatalf("agent messages on: %v", got)
	}
}

// importHub serves one DM, op@x's with w1: its own rows, another agent's
// row and a status line.
func importHub(t *testing.T) *httptest.Server {
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		switch r.URL.Path {
		case "/api/v1/auth/me":
			_, _ = io.WriteString(w, `{"id":"u-op"}`)
		case "/api/v1/chat/conversations/dm:agent:id-w1:user:u-op/messages":
			_, _ = io.WriteString(w, `{"messages":[
 {"id":"m2","sender":"agent:w1","senderId":"id-w1","type":"instruction","msg":"an answer","createdAt":"2026-10-06T10:01:00Z"},
 {"id":"m3","sender":"agent:w2","senderId":"id-w2","type":"instruction","msg":"another agent","createdAt":"2026-10-06T10:01:30Z"},
 {"id":"m4","sender":"agent:w1","senderId":"id-w1","type":"state-change","msg":"idle","createdAt":"2026-10-06T10:01:40Z"},
 {"id":"m1","sender":"user:op@x","senderId":"u-op","type":"instruction","msg":"a question","createdAt":"2026-10-06T10:00:00Z"}]}`)
		default:
			_, _ = io.WriteString(w, `{"messages":[]}`)
		}
	}))
	t.Cleanup(h.Close)
	return h
}

type opSession struct{}

func (opSession) Cookie(context.Context, string) (string, error) { return "sess", nil }
func (opSession) Invalidate(string, string)                      {}

// The import end to end, with a fake hub and a fake broker socket: the
// ids come from the hub's records, another agent's row and the hub's
// status lines are dropped, each row goes to the broker with its hub id,
// and the broker's refusals become notes, never errors; a broker that
// fails fails the import.
func TestHubChatImportToBroker(t *testing.T) {
	var mu sync.Mutex
	var got []broker.ChatImportRequest
	fail := false
	st := fakeOperatorSocket(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != broker.PathOperatorChatImport || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var req broker.ChatImportRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		got = append(got, req)
		failing := fail
		mu.Unlock()
		switch {
		case failing:
			w.Header().Set(broker.ReasonHeader, broker.ReasonChatUnavailable)
			w.WriteHeader(http.StatusServiceUnavailable)
		case req.Agent == "w2":
			w.Header().Set(broker.ReasonHeader, broker.ReasonChatNotAllowed)
			w.WriteHeader(http.StatusForbidden)
		case req.Agent == "boss":
			w.Header().Set(broker.ReasonHeader, broker.ReasonChatImportOff)
			w.WriteHeader(http.StatusForbidden)
		default:
			_ = json.NewEncoder(w).Encode(broker.ChatImportResponse{Imported: len(req.Rows), Skipped: 1})
		}
	})
	hub := importHub(t)
	target, _ := url.Parse(hub.URL)
	agents := map[string]string{"boss": "id-boss", "w1": "id-w1", "w2": "id-w2"}
	src := hubimport.HubImportSource(hubimport.Hub{Target: target}, opSession{}, []string{"op@x"}, agents)
	res, err := hubimport.ImportHubChats(context.Background(), src, brokerImporter{sock: st.OperatorSock()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	rooms := chatImportRooms(res)
	if len(rooms) != 3 || rooms[1].Agent != "w1" || rooms[1].Imported != 2 || rooms[1].Skipped != 1 || rooms[1].Note != "" ||
		!strings.Contains(rooms[0].Note, "agent messages") || !strings.Contains(rooms[2].Note, "does not exist") {
		t.Fatalf("rooms %+v", rooms)
	}
	var w1 broker.ChatImportRequest
	for _, r := range got {
		if r.Agent == "w1" {
			w1 = r
		}
	}
	if w1.Login != "op@x" || len(w1.Rows) != 2 || w1.Rows[0].Source != "m1" || w1.Rows[0].From != "user" || w1.Rows[1].Source != "m2" || w1.Rows[1].From != "agent" {
		t.Fatalf("w1 rows %+v", w1)
	}
	mu.Lock()
	fail = true
	mu.Unlock()
	if _, err := hubimport.ImportHubChats(context.Background(), src, brokerImporter{sock: st.OperatorSock()}, nil); err == nil {
		t.Fatal("a failing broker did not fail the import")
	}
	var rf *hubimport.Refused
	if _, _, err := (brokerImporter{sock: st.OperatorSock()}).Import(context.Background(), "op@x", "w1", nil); errors.As(err, &rf) || err == nil {
		t.Fatalf("a 503 = %v", err)
	}
}
