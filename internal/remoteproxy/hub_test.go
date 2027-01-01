package remoteproxy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// hubConfig is a hub's page: one operator, no agent. Every agent source
// fails the test if the page reads it.
func hubConfig(t *testing.T) Config {
	t.Helper()
	return Config{ServeHost: testServeHost, AllowedUsers: []string{chatOp}, Operators: []string{chatOp},
		Hub: "hub", ChatCentral: "chat.example",
		AgentRecords: func(context.Context) (map[string]AgentRecord, error) {
			t.Error("a hub's page read agent records")
			return nil, errors.New("no")
		},
		Spawned: func(context.Context) ([]SpawnedAgent, error) {
			t.Error("a hub's page read the spawned registry")
			return nil, errors.New("no")
		},
	}
}

// TestHubRouteTable pins a hub's rows: the page, its assets and manifest,
// the (empty) agent list, the events, the rooms rows and the rooms-admin
// rows, the files of messages, and push with its service worker. No row
// names an agent; no voice, spawn, wake, info, live, terminal or lifecycle row is left.
func TestHubRouteTable(t *testing.T) {
	var got []string
	for _, r := range newRouteTable(true).rows {
		got = append(got, r.method+" "+r.pattern)
		if r.act != ActPage && r.act != ActChat && r.act != ActRoomEdit && r.act != ActPush && r.act != ActFiles && r.act != ActFrame {
			t.Errorf("hub row %s %s has action %s", r.method, r.pattern, r.act)
		}
		if strings.Contains(r.pattern, "{agent}") || strings.Contains(r.pattern, "{name}") {
			t.Errorf("hub row %s %s names an agent", r.method, r.pattern)
		}
	}
	want := []string{
		"GET " + chatManifestPath,
		"GET " + chatAgentsPath,
		"GET " + chatEventsPath,
		"GET /lever/api/rooms",
		"GET /lever/api/rooms/{room}/messages",
		"GET /lever/api/rooms/{room}/notes",
		"POST /lever/api/rooms/{room}/messages",
		"POST /lever/api/rooms/{room}/read",
		"POST /lever/api/rooms",
		"GET /lever/api/rooms/candidates",
		"GET /lever/api/rooms/instances",
		"POST /lever/api/rooms/{room}/members",
		"POST /lever/api/rooms/{room}/members/remove",
		"POST /lever/api/rooms/{room}/name",
		"POST /lever/api/rooms/{room}/clear",
		"DELETE /lever/api/rooms/{room}",
		"POST /lever/api/rooms/{room}/files",
		"DELETE /lever/api/rooms/{room}/files/{file}",
		"GET /lever/api/rooms/{room}/messages/{message}/files/{n}",
		"GET /lever/api/rooms/{room}/messages/{message}/files/{n}/view",
		"GET /lever/view/{room}/{message}/{n}",
		"GET /lever/file/{room}/{message}/{n}",
		"GET " + chatFramePath,
		"GET " + unreadPath,
		"GET " + unreadScript,
		"GET " + chatFramePath + "/{instance}/{member}",
		"GET " + chatSWPath,
		"GET " + pushKeyPath,
		"POST " + pushSubsPath,
		"DELETE " + pushSubsPath,
	}
	for p := range filePageAssets {
		want = append(want, "GET "+p)
	}
	for p := range chatAssets {
		want = append(want, "GET "+p)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("hub rows:\n got %q\nwant %q", got, want)
	}
}

// TestHubDropsEveryOtherRow: every row a hub drops is a 404 (or a 405 where
// a kept row shares its path) for the hub's operator, even with
// Voice set.
func TestHubDropsEveryOtherRow(t *testing.T) {
	cfg := hubConfig(t)
	cfg.Voice = &VoiceConfig{}
	g := newTestHandler(cfg).(*gate)
	if g.voice != nil || g.speak != nil || g.push != nil {
		t.Fatal("a hub's page turned voice on, or push with no Push")
	}
	hub := newRouteTable(true)
	n := 0
	for _, row := range routeRows() {
		if hubRow(row) {
			continue
		}
		n++
		req := writeRequest(row, chatOp)
		if row.rule == ruleJSON {
			req.Header.Set("Content-Type", "application/json")
		}
		rw := serve(g, req)
		want := http.StatusNotFound
		if len(hub.forPath(rowPath(row.pattern))) > 0 {
			want = http.StatusMethodNotAllowed
		}
		if rw.Code != want {
			t.Errorf("%s %s on a hub: %d, want %d", row.method, row.pattern, rw.Code, want)
		}
	}
	if n < 20 {
		t.Fatalf("only %d rows dropped", n)
	}
}

// TestHubPageServes: the page, its manifest under the hub's name, and an
// agent list with no agent and no records read.
func TestHubPageServes(t *testing.T) {
	h := newTestHandler(hubConfig(t))
	if rw := chatDo(h, chatOp, "GET", chatPagePath); rw.Code != http.StatusOK {
		t.Fatalf("GET %s: %d", chatPagePath, rw.Code)
	}
	rw := chatDo(h, chatOp, "GET", chatManifestPath)
	var m chatManifest
	if rw.Code != http.StatusOK || json.Unmarshal(rw.Body.Bytes(), &m) != nil || m.ShortName != "hub" {
		t.Fatalf("manifest: %d %s", rw.Code, rw.Body)
	}
	rw = chatDo(h, chatOp, "GET", chatAgentsPath)
	var ans agentsAnswer
	if rw.Code != http.StatusOK || json.Unmarshal(rw.Body.Bytes(), &ans) != nil {
		t.Fatalf("agents: %d %s", rw.Code, rw.Body)
	}
	if ans.Login != chatOp || ans.Tier != "operator" || ans.Agents == nil || len(ans.Agents) != 0 ||
		ans.ChatServer != "chat.example" || ans.NewConversation || ans.Files != nil {
		t.Fatalf("agents answer: %s", rw.Body)
	}
	if !strings.Contains(rw.Body.String(), `"agents":[]`) {
		t.Fatalf("agents answer lists no empty array: %s", rw.Body)
	}
}

// A hub gives its operators the pinned instances' page addresses;
// a login with no tier gets none.
func TestHubAgentsPeers(t *testing.T) {
	cfg := hubConfig(t)
	cfg.Peers = []Peer{{Instance: "22222222-2222-4222-8222-222222222222", URL: "https://lab.example.com"}}
	g := newTestHandler(cfg).(*gate)
	rw := chatDo(g, chatOp, "GET", chatAgentsPath)
	var ans agentsAnswer
	if rw.Code != http.StatusOK || json.Unmarshal(rw.Body.Bytes(), &ans) != nil || len(ans.Peers) != 1 || ans.Peers[0] != cfg.Peers[0] {
		t.Fatalf("operator: %d %s", rw.Code, rw.Body)
	}
	rw = httptest.NewRecorder()
	g.serveAgents(rw, proxyRequest("GET", chatAgentsPath, nil), &AuditLine{}, g.viewerFor(context.Background(), "nobody@example.com"))
	if rw.Code != http.StatusOK || strings.Contains(rw.Body.String(), "lab.example.com") {
		t.Fatalf("no tier: %d %s", rw.Code, rw.Body)
	}
}

// TestHubGateRefusesForgedLogins: the gate decides a hub's logins as any
// page's: no header, an unlisted login, a second header and a login whose
// grant is gone are refused before any route.
func TestHubGateRefusesForgedLogins(t *testing.T) {
	sink := &auditSink{}
	cfg := hubConfig(t)
	cfg.Audit = sink.add
	revoked := "gone@x"
	cfg.AllowedUsers = append(cfg.AllowedUsers, revoked)
	cfg.Operators = append(cfg.Operators, revoked)
	cfg.LoginCurrent = func(login string) error {
		if login == revoked {
			return errors.New("no grant")
		}
		return nil
	}
	h := newTestHandler(cfg)
	for _, tc := range []struct {
		name   string
		logins []string
		want   Decision
	}{
		{"no header", nil, DecisionDenyUser},
		{"unlisted", []string{"z@x"}, DecisionDenyUser},
		{"another case", []string{"OP@x"}, DecisionDenyUser},
		{"two headers", []string{chatOp, chatOp}, DecisionDenyUser},
		{"no grant", []string{revoked}, DecisionDenyRevoked},
	} {
		for _, p := range []string{chatPagePath, chatAgentsPath, "/lever/api/rooms"} {
			req := proxyRequest("GET", p, nil)
			for _, l := range tc.logins {
				req.Header.Add("Tailscale-User-Login", l)
			}
			rw := serve(h, req)
			if rw.Code != http.StatusForbidden {
				t.Errorf("%s, GET %s: %d, want 403", tc.name, p, rw.Code)
				continue
			}
			if l := sink.all(); len(l) == 0 || l[len(l)-1].Decision != tc.want {
				t.Errorf("%s, GET %s: audit %+v, want %s", tc.name, p, l[len(l)-1], tc.want)
			}
		}
	}
	if rw := chatDo(h, chatOp, "GET", chatPagePath); rw.Code != http.StatusOK {
		t.Fatalf("the listed login: %d", rw.Code)
	}
}
