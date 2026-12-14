package host

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/remoteproxy"
)

// The client carries the login and the page's fields to the broker, keeps
// a refusal's status and word, and the confirm question only with its word.
func TestRoomAdminClient(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		got = nil
		_ = json.Unmarshal(raw, &got)
		switch r.URL.Path {
		case broker.PathOperatorRoomsCreate:
			w.Header().Set(broker.ReasonHeader, broker.ReasonRoomConfirm)
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(broker.ChatRefusal{Reason: broker.ReasonRoomConfirm, Note: "alice (contact) will be able to message w1", Token: "t1"})
		case broker.PathOperatorRoomsAdd:
			w.Header().Set(broker.ReasonHeader, broker.ReasonRoomConfig)
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(broker.ChatRefusal{Reason: broker.ReasonRoomConfig, Note: "not for the page"})
		case broker.PathOperatorAgentSpawn:
			_ = json.NewEncoder(w).Encode(broker.SpawnResponse{Name: "bench-2", Template: "bench", Phase: "running"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := &roomAdminClient{client: srv.Client(), base: srv.URL}
	_, err := c.Create(t.Context(), "op@x", remoteproxy.RoomCreate{Name: "plans", Agents: []string{"w1"}})
	var ae *remoteproxy.AdminError
	if !errors.As(err, &ae) || ae.Status != http.StatusConflict || ae.Word != "confirm" || ae.Confirm != "alice (contact) will be able to message w1" || ae.Token != "t1" {
		t.Fatalf("create: %v", err)
	}
	if got["login"] != "op@x" || got["name"] != "plans" || got["token"] != nil {
		t.Fatalf("create body %v", got)
	}
	// The resend carries the token.
	_, _ = c.Create(t.Context(), "op@x", remoteproxy.RoomCreate{Name: "plans", Agents: []string{"w1"}, Token: "t1"})
	if got["token"] != "t1" {
		t.Fatalf("create body %v", got)
	}
	_, err = c.Member(t.Context(), "op@x", "r1", true, remoteproxy.RoomMember{Agent: "w2"})
	if !errors.As(err, &ae) || ae.Word != "config-room" || ae.Confirm != "" {
		t.Fatalf("add: %v %+v", err, ae)
	}
	res, err := c.Spawn(t.Context(), "op@x", remoteproxy.SpawnBody{Template: "bench", Task: "go"})
	if err != nil || res.Name != "bench-2" || got["login"] != "op@x" || got["obtain"] != nil || got["by"] != nil {
		t.Fatalf("spawn: %+v %v body %v", res, err, got)
	}
}

// The broker answers in its own snake_case; the client copies each answer
// into the proxy's types, so the page gets canPost and maxInstances.
func TestRoomAdminClientAnswersInThePagesNames(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case broker.PathOperatorRoomsCreate, broker.PathOperatorRoomsAdd:
			if r.URL.Path == broker.PathOperatorRoomsCreate {
				w.WriteHeader(http.StatusCreated)
			}
			_ = json.NewEncoder(w).Encode(broker.ChatRoom{ID: "r1", Name: "plans", Kind: "page", Source: "page", CanPost: true, CanChange: true,
				Contacts: true, Members: []broker.ChatMember{{Kind: "agent", Name: "w1"}, {Kind: "user", Handle: "alice", Tier: "contact", Login: "a@x"}}})
		case broker.PathOperatorRoomsCands:
			_ = json.NewEncoder(w).Encode(broker.RoomCandidatesResponse{Agents: []broker.RoomCandidate{{Kind: "agent", Name: "w1", Role: "worker"}},
				People: []broker.RoomCandidate{{Kind: "user", Handle: "alice", Tier: "contact", Login: "a@x"}}})
		case broker.PathOperatorAgentList:
			_ = json.NewEncoder(w).Encode(broker.AgentListResponse{Templates: []broker.TemplateEntry{{Name: "bench", Prefix: "bench", MaxInstances: 3,
				MaxRunning: 2, Instances: 1, Running: 1, ManagerMay: true, MemorySizes: []broker.MemorySize{{Name: "8GiB", Bytes: 8 << 30}}, MemoryDefault: "8GiB"}}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := &roomAdminClient{client: srv.Client(), base: srv.URL}
	page := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	room, err := c.Create(t.Context(), "op@x", remoteproxy.RoomCreate{Name: "plans"})
	wantRoom := `{"id":"r1","name":"plans","kind":"page","source":"page","canPost":true,"canChange":true,"contacts":true,` +
		`"members":[{"kind":"agent","name":"w1"},{"kind":"user","handle":"alice","tier":"contact","login":"a@x"}]}`
	if err != nil || page(room) != wantRoom {
		t.Errorf("create: %v\n got %s\nwant %s", err, page(room), wantRoom)
	}
	if room, err := c.Member(t.Context(), "op@x", "r1", true, remoteproxy.RoomMember{Agent: "w1"}); err != nil || page(room) != wantRoom {
		t.Errorf("add: %v %s", err, page(room))
	}
	cands, err := c.Candidates(t.Context(), "op@x")
	if want := `{"agents":[{"kind":"agent","name":"w1","role":"worker"}],"people":[{"kind":"user","handle":"alice","tier":"contact","login":"a@x"}]}`; err != nil || page(cands) != want {
		t.Errorf("candidates: %v %s", err, page(cands))
	}
	ts, err := c.Templates(t.Context(), "op@x")
	if want := `[{"name":"bench","maxInstances":3,"instances":1,"maxRunning":2,"running":1,"memorySizes":[{"name":"8GiB","bytes":8589934592}],"memoryDefault":"8GiB"}]`; err != nil || page(ts) != want {
		t.Errorf("templates: %v %s", err, page(ts))
	}
}
