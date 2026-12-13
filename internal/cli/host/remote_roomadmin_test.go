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
