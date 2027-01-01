package host

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/chatserver"
	"github.com/stevegeek/lever/v2/internal/remoteproxy"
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
		case broker.PathOperatorRoomsRename:
			_ = json.NewEncoder(w).Encode(broker.ChatRoom{ID: "r1", Name: "duo", Kind: "page", Source: "page", CanPost: true, CanChange: true})
		case broker.PathOperatorRoomsClear:
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(broker.RoomClearResponse{Pending: true})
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
	room, err := c.Rename(t.Context(), "op@x", "r1", "duo")
	if err != nil || room.ID != "r1" || room.Name != "duo" || got["login"] != "op@x" || got["room"] != "r1" || got["name"] != "duo" {
		t.Fatalf("rename: %+v %v body %v", room, err, got)
	}
	if pending, err := c.Clear(t.Context(), "op@x", "r1"); err != nil || !pending || got["login"] != "op@x" || got["room"] != "r1" {
		t.Fatalf("clear: %v body %v", err, got)
	}
	res, err := c.Spawn(t.Context(), "op@x", remoteproxy.SpawnBody{Template: "bench", Task: "go"})
	if err != nil || res.Name != "bench-2" || got["login"] != "op@x" || got["obtain"] != nil || got["by"] != nil {
		t.Fatalf("spawn: %+v %v body %v", res, err, got)
	}
}

// A shared room's create and member bodies carry the instances and their
// agents; the instances answer keeps only what the page can show.
func TestRoomAdminClientShared(t *testing.T) {
	const inst = "11111111-2222-4333-8444-555555555555"
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		got = nil
		_ = json.Unmarshal(raw, &got)
		switch r.URL.Path {
		case broker.PathOperatorRoomsCreate:
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(broker.ChatRoom{ID: "r1", Kind: "page", Shared: true})
		case broker.PathOperatorRoomsAdd:
			_ = json.NewEncoder(w).Encode(broker.ChatRoom{ID: "r1", Kind: "page", Shared: true})
		case broker.PathOperatorRoomsInstances:
			if r.URL.Query().Get("login") != "op@x" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_ = json.NewEncoder(w).Encode(broker.RoomInstancesResponse{Instances: []broker.RoomInstanceView{
				{ID: inst, Name: "Other", Fingerprint: "0123456789abcdef0123456789abcdef", Pinned: true, Fresh: true, Offered: []chatserver.AgentOffer{{Name: "w1", Label: "Site\x1b[31m editor", State: chatserver.AgentIdle}, {Name: "<b>", State: chatserver.AgentIdle}, {Name: "w2", State: "<i>"}}},
				{ID: inst, Name: "bad‮", Fingerprint: "0123456789abcdef0123456789abcdef"},
				{ID: "x", Fingerprint: "0123456789abcdef0123456789abcdef"},
				{ID: inst, Fingerprint: "nothex"},
			}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := &roomAdminClient{client: srv.Client(), base: srv.URL}
	room, err := c.Create(t.Context(), "op@x", remoteproxy.RoomCreate{Name: "plans", People: []string{"op@x"},
		Shared: []remoteproxy.RoomInstance{{Instance: inst, Agents: []string{"w1"}}}})
	if err != nil || !room.Shared {
		t.Fatalf("create: %v %+v", err, room)
	}
	if sh, _ := json.Marshal(got["shared"]); string(sh) != `[{"agents":["w1"],"instance":"`+inst+`"}]` {
		t.Fatalf("create body %v", got)
	}
	if _, err := c.Member(t.Context(), "op@x", "r1", true, remoteproxy.RoomMember{Instance: inst, Agents: []string{"w2"}}); err != nil {
		t.Fatal(err)
	}
	if got["instance"] != inst || got["agents"].([]any)[0] != "w2" || got["agent"] != nil {
		t.Fatalf("member body %v", got)
	}
	is, err := c.Instances(t.Context(), "op@x")
	if err != nil || len(is.Instances) != 2 {
		t.Fatalf("instances: %v %+v", err, is)
	}
	if a := is.Instances[0]; a.Name != "Other" || !a.Pinned || !a.Fresh || len(a.Offered) != 1 || a.Offered[0].Name != "w1" || strings.Contains(a.Offered[0].Label, "\x1b") {
		t.Fatalf("instance %+v", a)
	}
	if b := is.Instances[1]; b.Name != "" || b.Pinned || len(b.Offered) != 0 {
		t.Fatalf("instance with a bad name %+v", b)
	}
	if _, err := c.Instances(t.Context(), "other@x"); err == nil {
		t.Fatal("a refusal was not an error")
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
	wantRoom := `{"id":"r1","name":"plans","source":"page","canPost":true,"canChange":true,"contacts":true,` +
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

// A change the chat server has yet to take is 202 with pending: it stands,
// and the page's room says pending; a server's refusal keeps its word.
func TestRoomAdminClientPending(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case broker.PathOperatorRoomsRename:
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(broker.ChatRoom{ID: "r1", Name: "duo", Kind: "page", Source: "page", CanPost: true, Pending: true})
		case broker.PathOperatorRoomsDelete:
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(broker.ChatRoom{ID: "r1", Pending: true})
		case broker.PathOperatorRoomsAdd:
			w.Header().Set(broker.ReasonHeader, broker.ReasonRoomServerRefused)
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(broker.ChatRefusal{Reason: broker.ReasonRoomServerRefused, Note: "changed here"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := &roomAdminClient{client: srv.Client(), base: srv.URL}
	room, err := c.Rename(t.Context(), "op@x", "r1", "duo")
	if err != nil || !room.Pending || room.Name != "duo" {
		t.Fatalf("rename: %+v %v", room, err)
	}
	if err := c.Delete(t.Context(), "op@x", "r1", false); err != nil {
		t.Fatalf("delete: %v", err)
	}
	_, err = c.Member(t.Context(), "op@x", "r1", true, remoteproxy.RoomMember{Agent: "w2"})
	var ae *remoteproxy.AdminError
	if !errors.As(err, &ae) || ae.Status != http.StatusBadGateway || ae.Word != "server-refused" {
		t.Fatalf("add: %v", err)
	}
}
