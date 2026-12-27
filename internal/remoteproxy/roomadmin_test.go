package remoteproxy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeAdmin records each call to the room and start backends and answers
// err when set.
type fakeAdmin struct {
	mu    sync.Mutex
	calls []string
	err   error
}

func (f *fakeAdmin) note(s string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, s)
	return f.err
}

func (f *fakeAdmin) Candidates(_ context.Context, login string) (RoomCandidates, error) {
	return RoomCandidates{Agents: []RoomCandidate{{Kind: "agent", Name: "w1"}}}, f.note("candidates " + login)
}

func (f *fakeAdmin) Create(_ context.Context, login string, req RoomCreate) (AdminRoom, error) {
	call := "create " + login + " " + req.Name + " " + strings.Join(req.Agents, ",") + " " + req.Token
	for _, s := range req.Shared {
		call += " shared " + s.Instance + ":" + strings.Join(s.Agents, ",")
	}
	return AdminRoom{ID: "r1", Name: req.Name}, f.note(call)
}

func (f *fakeAdmin) Member(_ context.Context, login, room string, add bool, req RoomMember) (AdminRoom, error) {
	verb := "remove"
	if add {
		verb = "add"
	}
	call := verb + " " + login + " " + room + " " + req.Agent + req.Person
	if req.Instance != "" {
		call += "instance " + req.Instance + ":" + strings.Join(req.Agents, ",")
	}
	return AdminRoom{ID: room}, f.note(call)
}

func (f *fakeAdmin) Instances(_ context.Context, login string) (RoomInstances, error) {
	return RoomInstances{Instances: []RoomInstanceInfo{{ID: "i1", Name: "other", Fingerprint: "ab", Offered: []OfferedAgent{{Name: "w9", State: "idle"}}}}}, f.note("instances " + login)
}

func (f *fakeAdmin) Delete(_ context.Context, login, room string, force bool) error {
	if force {
		return f.note("delete-force " + login + " " + room)
	}
	return f.note("delete " + login + " " + room)
}

func (f *fakeAdmin) Rename(_ context.Context, login, room, name string) (AdminRoom, error) {
	return AdminRoom{ID: room, Name: name}, f.note("rename " + login + " " + room + " " + name)
}

func (f *fakeAdmin) Clear(_ context.Context, login, room string) (bool, error) {
	return room == "r2", f.note("clear " + login + " " + room)
}

func (f *fakeAdmin) Templates(_ context.Context, login string) ([]TemplateInfo, error) {
	return []TemplateInfo{{Name: "bench", MaxInstances: 3}}, f.note("templates " + login)
}

func (f *fakeAdmin) Spawn(_ context.Context, login string, req SpawnBody) (SpawnResult, error) {
	return SpawnResult{Name: "bench-2", Template: req.Template}, f.note("spawn " + login + " " + req.Template + " " + req.Task)
}

func (f *fakeAdmin) last() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		return ""
	}
	return f.calls[len(f.calls)-1]
}

func adminGate(t *testing.T, f *fakeAdmin, lines *lockedLines) http.Handler {
	t.Helper()
	cfg := chatConfig(t, nil)
	if lines != nil {
		cfg.Audit = lines.add
	}
	if f != nil {
		cfg.RoomAdmin, cfg.Spawner = f, f
	}
	return newTestHandler(cfg)
}

func adminRequest(method, path, login, body string) *http.Request {
	var req *http.Request
	if body == "" {
		req = proxyRequest(method, path, nil)
	} else {
		req = proxyRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Tailscale-User-Login", login)
	req.Header.Set("Origin", "https://"+testServeHost)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	return req
}

func adminBody(t *testing.T, rw *httptest.ResponseRecorder) map[string]string {
	t.Helper()
	var out map[string]string
	if err := json.Unmarshal(rw.Body.Bytes(), &out); err != nil {
		t.Fatalf("body %q: %v", rw.Body, err)
	}
	return out
}

// Each route reaches its backend with the operator's login and the page's
// fields, and answers what it answered.
func TestRoomAdminRoutes(t *testing.T) {
	f := &fakeAdmin{}
	var lines lockedLines
	h := adminGate(t, f, &lines)
	cases := []struct {
		method, path, body string
		status             int
		call               string
	}{
		{"GET", "/lever/api/rooms/candidates", "", http.StatusOK, "candidates " + chatOp},
		{"GET", "/lever/api/rooms/instances", "", http.StatusOK, "instances " + chatOp},
		{"POST", "/lever/api/rooms", `{"name":"plans","agents":["w1"],"people":["c@x"],"token":"t1"}`, http.StatusCreated, "create " + chatOp + " plans w1 t1"},
		{"POST", "/lever/api/rooms", `{"name":"hub","people":["c@x"],"shared":[{"instance":"i1","agents":["w9","w8"]}]}`, http.StatusCreated, "create " + chatOp + " hub   shared i1:w9,w8"},
		{"POST", "/lever/api/rooms/r1/members", `{"agent":"w2"}`, http.StatusOK, "add " + chatOp + " r1 w2"},
		{"POST", "/lever/api/rooms/r1/members", `{"instance":"i1","agents":["w9"]}`, http.StatusOK, "add " + chatOp + " r1 instance i1:w9"},
		{"POST", "/lever/api/rooms/r1/members/remove", `{"instance":"i1"}`, http.StatusOK, "remove " + chatOp + " r1 instance i1:"},
		{"POST", "/lever/api/rooms/r1/members/remove", `{"person":"op@x"}`, http.StatusOK, "remove " + chatOp + " r1 op@x"},
		{"POST", "/lever/api/rooms/r1/name", `{"name":"duo"}`, http.StatusOK, "rename " + chatOp + " r1 duo"},
		{"POST", "/lever/api/rooms/r1/clear", `{}`, http.StatusOK, "clear " + chatOp + " r1"},
		{"DELETE", "/lever/api/rooms/r1", "", http.StatusOK, "delete " + chatOp + " r1"},
		{"DELETE", "/lever/api/rooms/r1", `{"force":true}`, http.StatusOK, "delete-force " + chatOp + " r1"},
		{"DELETE", "/lever/api/rooms/r1", `{"force":false}`, http.StatusOK, "delete " + chatOp + " r1"},
		{"GET", "/lever/api/templates", "", http.StatusOK, "templates " + chatOp},
		{"POST", "/lever/api/agents", `{"template":"bench","task":"run it","label":"b","memory":"4GiB"}`, http.StatusCreated, "spawn " + chatOp + " bench run it"},
	}
	for _, c := range cases {
		rw := serve(h, adminRequest(c.method, c.path, chatOp, c.body))
		if rw.Code != c.status || f.last() != c.call {
			t.Errorf("%s %s: %d %s, call %q", c.method, c.path, rw.Code, rw.Body, f.last())
		}
		if d := lines.last().Decision; d != DecisionRoomEdit && d != DecisionSpawn {
			t.Errorf("%s %s: decision %s", c.method, c.path, d)
		}
	}
}

// Every refusal before the backend: a contact (by authorize, and again by
// the handler), a body with a field the page may not send, a member
// request that names no party or two, and no backend at all.
func TestRoomAdminRefusals(t *testing.T) {
	f := &fakeAdmin{}
	h := adminGate(t, f, nil)
	cases := []struct {
		what, method, path, login, body string
		status                          int
		word                            string
	}{
		{"a contact makes a room", "POST", "/lever/api/rooms", "c@x", `{"name":"x"}`, http.StatusForbidden, "not-allowed"},
		{"a contact lists candidates", "GET", "/lever/api/rooms/candidates", "c@x", "", http.StatusForbidden, "not-allowed"},
		{"a contact lists instances", "GET", "/lever/api/rooms/instances", "c@x", "", http.StatusForbidden, "not-allowed"},
		{"a contact makes a shared room", "POST", "/lever/api/rooms", "c@x", `{"name":"x","shared":[{"instance":"i1"}]}`, http.StatusForbidden, "not-allowed"},
		{"an unknown key of a shared instance", "POST", "/lever/api/rooms", chatOp, `{"name":"x","shared":[{"instance":"i1","hub":"i2"}]}`, http.StatusBadRequest, "bad-request"},
		{"a shared instance as a string", "POST", "/lever/api/rooms", chatOp, `{"name":"x","shared":["i1"]}`, http.StatusBadRequest, "bad-request"},
		{"an instance and an agent", "POST", "/lever/api/rooms/r1/members", chatOp, `{"instance":"i1","agent":"w1"}`, http.StatusBadRequest, "bad-request"},
		{"agents with no instance", "POST", "/lever/api/rooms/r1/members", chatOp, `{"person":"op@x","agents":["w1"]}`, http.StatusBadRequest, "bad-request"},
		{"agents on an instance remove", "POST", "/lever/api/rooms/r1/members/remove", chatOp, `{"instance":"i1","agents":["w1"]}`, http.StatusBadRequest, "bad-request"},
		{"a token on an instance add", "POST", "/lever/api/rooms/r1/members", chatOp, `{"instance":"i1","token":"t1"}`, http.StatusBadRequest, "bad-request"},
		{"a contact starts an agent", "POST", "/lever/api/agents", "c@x", `{"template":"bench"}`, http.StatusForbidden, "not-allowed"},
		{"a contact lists templates", "GET", "/lever/api/templates", "c@x", "", http.StatusForbidden, "not-allowed"},
		{"an unknown field", "POST", "/lever/api/rooms", chatOp, `{"name":"x","made_by":"y"}`, http.StatusBadRequest, "bad-request"},
		{"two values", "POST", "/lever/api/rooms", chatOp, `{"name":"x"}{"name":"y"}`, http.StatusBadRequest, "bad-request"},
		{"no body", "POST", "/lever/api/rooms", chatOp, "", http.StatusBadRequest, "bad-request"},
		{"no party", "POST", "/lever/api/rooms/r1/members", chatOp, `{}`, http.StatusBadRequest, "bad-request"},
		{"two parties", "POST", "/lever/api/rooms/r1/members", chatOp, `{"agent":"w1","person":"op@x"}`, http.StatusBadRequest, "bad-request"},
		{"a token on a remove", "POST", "/lever/api/rooms/r1/members/remove", chatOp, `{"agent":"w1","token":"t1"}`, http.StatusBadRequest, "bad-request"},
		{"the old confirm flag", "POST", "/lever/api/rooms/r1/members", chatOp, `{"agent":"w1","confirm":true}`, http.StatusBadRequest, "bad-request"},
		{"a body on a delete", "DELETE", "/lever/api/rooms/r1", chatOp, `{"x":1}`, http.StatusBadRequest, "bad-request"},
		{"a contact renames", "POST", "/lever/api/rooms/r1/name", "c@x", `{"name":"y"}`, http.StatusForbidden, "not-allowed"},
		{"a contact clears", "POST", "/lever/api/rooms/r1/clear", "c@x", `{}`, http.StatusForbidden, "not-allowed"},
		{"a clear with a field", "POST", "/lever/api/rooms/r1/clear", chatOp, `{"force":true}`, http.StatusBadRequest, "bad-request"},
		{"a rename with no name", "POST", "/lever/api/rooms/r1/name", chatOp, `{}`, http.StatusBadRequest, "bad-request"},
		{"a rename with another field", "POST", "/lever/api/rooms/r1/name", chatOp, `{"name":"y","id":"r2"}`, http.StatusBadRequest, "bad-request"},
		{"grants", "POST", "/lever/api/agents", chatOp, `{"template":"bench","obtain":["db.read"]}`, http.StatusBadRequest, "bad-request"},
		{"a creator", "POST", "/lever/api/agents", chatOp, `{"template":"bench","by":"ssh:x"}`, http.StatusBadRequest, "bad-request"},
		{"a login", "POST", "/lever/api/agents", chatOp, `{"template":"bench","login":"other@x"}`, http.StatusBadRequest, "bad-request"},
		{"no template", "POST", "/lever/api/agents", chatOp, `{"task":"x"}`, http.StatusBadRequest, "bad-request"},
	}
	for _, c := range cases {
		rw := serve(h, adminRequest(c.method, c.path, c.login, c.body))
		if rw.Code != c.status || adminBody(t, rw)["error"] != c.word {
			t.Errorf("%s: %d %s, want %d %s", c.what, rw.Code, rw.Body, c.status, c.word)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("a refused request reached the broker: %v", f.calls)
	}
	// The handler checks the tier again, whatever the table says.
	g := openGate(t, chatConfig(t, nil))
	g.cfg.RoomAdmin = f
	rw := httptest.NewRecorder()
	serveRoomCreate(g, &call{w: rw, r: adminRequest("POST", "/lever/api/rooms", "c@x", `{"name":"x"}`), line: &AuditLine{}, login: "c@x"})
	if rw.Code != http.StatusForbidden || len(f.calls) != 0 {
		t.Fatalf("the handler's own check: %d", rw.Code)
	}
	// No backend: unavailable.
	h = adminGate(t, nil, nil)
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/lever/api/rooms", `{"name":"x"}`}, {"GET", "/lever/api/templates", ""}, {"POST", "/lever/api/agents", `{"template":"b"}`},
	} {
		if rw := serve(h, adminRequest(c.method, c.path, chatOp, c.body)); rw.Code != http.StatusServiceUnavailable {
			t.Errorf("%s with no backend: %d", c.path, rw.Code)
		}
	}
}

// Only listed words of the broker's refusals reach the page, with their
// status; the confirm question and its token ride only with their word;
// anything else is unavailable.
func TestRoomAdminRefusalWords(t *testing.T) {
	f := &fakeAdmin{}
	h := adminGate(t, f, nil)
	cases := []struct {
		err     error
		path    string
		status  int
		word    string
		confirm string
	}{
		{&AdminError{Status: 409, Word: "confirm", Confirm: "alice (contact) will be able to message w1", Token: "t1"}, "/lever/api/rooms", 409, "confirm", "alice (contact) will be able to message w1"},
		{&AdminError{Status: 409, Word: "config-room"}, "/lever/api/rooms", 409, "config-room", ""},
		{&AdminError{Status: 403, Word: "contact-not-allowed", Confirm: "x"}, "/lever/api/rooms", 403, "contact-not-allowed", ""},
		{&AdminError{Status: 429, Word: "rate"}, "/lever/api/rooms", 429, "rate", ""},
		{&AdminError{Status: 409, Word: "no-rooms-admin"}, "/lever/api/rooms", 503, "unavailable", ""},
		{&AdminError{Status: 403, Word: "the broker's own words"}, "/lever/api/rooms", 503, "unavailable", ""},
		{&AdminError{Status: 409, Word: "template-full"}, "/lever/api/rooms", 503, "unavailable", ""},
		{&AdminError{Status: 409, Word: "template-full"}, "/lever/api/agents", 409, "template-full", ""},
		{&AdminError{Status: 429, Word: "rate-limited"}, "/lever/api/agents", 429, "rate-limited", ""},
		{&AdminError{Status: 502, Word: "runtime-error"}, "/lever/api/agents", 503, "unavailable", ""},
		{errors.New("dial unix: no such file"), "/lever/api/agents", 503, "unavailable", ""},
	}
	for _, c := range cases {
		f.err = c.err
		body := `{"name":"x"}`
		if c.path == "/lever/api/agents" {
			body = `{"template":"bench"}`
		}
		rw := serve(h, adminRequest("POST", c.path, chatOp, body))
		got := adminBody(t, rw)
		wantToken := map[bool]string{true: "t1"}[c.confirm != ""]
		if rw.Code != c.status || got["error"] != c.word || got["confirm"] != c.confirm || got["token"] != wantToken {
			t.Errorf("%v on %s: %d %v", c.err, c.path, rw.Code, got)
		}
	}
}

// DELETE /lever/api/rooms/{room} needs no body and no content type: a
// real HTTP request with neither reaches the backend and answers
// {"deleted":true}.
func TestRoomDeleteNeedsNoBody(t *testing.T) {
	f := &fakeAdmin{}
	srv := httptest.NewServer(adminGate(t, f, nil))
	defer srv.Close()
	req, err := http.NewRequest(http.MethodDelete, srv.URL+"/lever/api/rooms/r1", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = testServeHost
	req.Header.Set("Tailscale-User-Login", chatOp)
	req.Header.Set("Origin", "https://"+testServeHost)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got map[string]bool
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil || resp.StatusCode != http.StatusOK || !got["deleted"] {
		t.Fatalf("%d %v %v", resp.StatusCode, got, err)
	}
	if f.last() != "delete "+chatOp+" r1" {
		t.Fatalf("calls %v", f.calls)
	}
}

// A start's body fits a task of agentrt.MaxTaskBytes (96 KiB, plan 4.8);
// a body past spawnBodyLimit is refused before the broker.
func TestSpawnBodyFitsTheTaskCap(t *testing.T) {
	f := &fakeAdmin{}
	h := adminGate(t, f, nil)
	task := strings.Repeat("a", 96<<10) // agentrt.MaxTaskBytes
	if rw := serve(h, adminRequest("POST", "/lever/api/agents", chatOp, `{"template":"bench","task":"`+task+`"}`)); rw.Code != http.StatusCreated {
		t.Fatalf("a 96 KiB task: %d %s", rw.Code, rw.Body)
	}
	big := strings.Repeat("a", spawnBodyLimit)
	if rw := serve(h, adminRequest("POST", "/lever/api/agents", chatOp, `{"template":"bench","task":"`+big+`"}`)); rw.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("a body past the limit: %d", rw.Code)
	}
}

// The words of a change the chat server did not take reach the page with
// their status.
func TestRoomServerWordsReachThePage(t *testing.T) {
	for _, ae := range []*AdminError{
		{Status: http.StatusBadGateway, Word: "server-refused"},
		{Status: http.StatusConflict, Word: "server-ahead"},
		{Status: http.StatusConflict, Word: "too-many-deleted"},
		{Status: http.StatusConflict, Word: "not-offered"},
		{Status: http.StatusConflict, Word: "unchecked"},
	} {
		if code, body := adminRefusal(ae, roomWords); code != ae.Status || body["error"] != ae.Word {
			t.Errorf("%+v: %d %v", ae, code, body)
		}
	}
}

// A page-chosen agent name is bounded in the audit line.
func TestRoomMemberAuditBounded(t *testing.T) {
	f := &fakeAdmin{}
	var lines lockedLines
	h := adminGate(t, f, &lines)
	long := strings.Repeat("w", 4*maxAuditFieldLen)
	rw := serve(h, adminRequest("POST", "/lever/api/rooms/r1/members", chatOp, `{"agent":"`+long+`"}`))
	if rw.Code != http.StatusOK {
		t.Fatalf("add = %d %s", rw.Code, rw.Body)
	}
	if got := lines.last().Agent; len(got) > maxAuditFieldLen+len("…") {
		t.Fatalf("the audit line's agent is %d bytes", len(got))
	}
}
