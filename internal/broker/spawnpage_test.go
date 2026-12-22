package broker

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/rooms"
)

// Starting an agent from the page (plan 4.8): the spawn route with the
// login. testConfig's logins: op@x an operator, c@x a contact.

func pageSpawn(t *testing.T, e *spawnEnv, body string) (int, string) {
	t.Helper()
	rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentSpawn, body)
	return rec.Code, rec.Header().Get(ReasonHeader)
}

// Each refusal: a contact, an unknown or empty-but-present login cannot
// start; the page may not choose grants or a creator, nor send a field
// the route does not know; the task holds no control character; 10 starts
// an hour for a login.
func TestPageSpawnRefusals(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{})
	cases := []struct {
		what, body string
		status     int
		word       string
	}{
		{"a contact", `{"login":"c@x","template":"session","task":"x"}`, http.StatusForbidden, ReasonRoomNotAllowed},
		{"an unknown login", `{"login":"nobody@x","template":"session","task":"x"}`, http.StatusForbidden, ReasonRoomNotAllowed},
		{"an agent's name", `{"login":"worker","template":"session","task":"x"}`, http.StatusForbidden, ReasonRoomNotAllowed},
		{"grants", `{"login":"op@x","template":"session","task":"x","obtain":["db.read"]}`, http.StatusBadRequest, ReasonBadRequest},
		{"a creator", `{"login":"op@x","template":"session","task":"x","by":"ssh:sched"}`, http.StatusBadRequest, ReasonBadRequest},
		{"an input", `{"login":"op@x","template":"session","task":"x","input":"ticket-1"}`, http.StatusBadRequest, ReasonBadRequest},
		{"an unknown field", `{"login":"op@x","template":"session","task":"x","creator":"me"}`, http.StatusBadRequest, ReasonBadRequest},
		{"a control character", `{"login":"op@x","template":"session","task":"go\u0007"}`, http.StatusBadRequest, ReasonBadTask},
		{"a hidden character", `{"login":"op@x","template":"session","task":"go​ on"}`, http.StatusBadRequest, ReasonBadTask},
		{"a flag-shaped task", `{"login":"op@x","template":"session","task":"--help"}`, http.StatusBadRequest, ReasonBadTask},
		{"a bad label", `{"login":"op@x","template":"session","task":"x","label":"a\u0007"}`, http.StatusBadRequest, ReasonBadLabel},
	}
	for _, c := range cases {
		if code, word := pageSpawn(t, e, c.body); code != c.status || word != c.word {
			t.Errorf("%s: %d %q, want %d %q", c.what, code, word, c.status, c.word)
		}
	}
	if len(e.rt.started) != 0 {
		t.Fatalf("a refused start started %+v", e.rt.started)
	}
	for range pageSpawnsPerHour {
		e.b.pageSpawns.take("op@x", time.Now(), 0, 0, 0)
	}
	if code, word := pageSpawn(t, e, `{"login":"op@x","template":"session","task":"x"}`); code != http.StatusTooManyRequests || word != ReasonRateLimited {
		t.Fatalf("the 11th start: %d %q", code, word)
	}
}

// A start from the page is the host's spawn with the operator's templates:
// the login (remote:<login>) is the creator, which the info modal shows as
// started_by, the template's grants are the agent's, and the system line
// for the agent's room of two with the caller makes no record.
func TestPageSpawnStarts(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{})
	rec := callOperator(t, e.b, http.MethodPost, PathOperatorAgentSpawn, `{"login":"op@x","template":"session","task":"review the PR","label":"PR 42"}`)
	var got SpawnResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	r, ok := e.b.workers.record(got.Name)
	if !ok || r.CreatedBy != "remote:op@x" || r.Obtain != nil || r.Label != "PR 42" {
		t.Fatalf("record %+v", r)
	}
	info := callOperator(t, e.b, http.MethodGet, PathOperatorAgentsInfo+"?login=op@x&agent="+got.Name, "")
	var ai AgentInfo
	if info.Code != http.StatusOK || json.Unmarshal(info.Body.Bytes(), &ai) != nil || ai.StartedBy != "remote:op@x" {
		t.Fatalf("info %d %s", info.Code, info.Body)
	}
	if e.b.managerMayReach(got.Name) {
		t.Fatal("the manager may reach an agent an operator started")
	}
	// The agent's room of two with the caller has no record yet, and a
	// system line makes none (design 4.3, lazy): the line is not written.
	msgs, _, err := e.b.readRoom(t.Context(), rooms.User("op@x"), rooms.DirectKey(got.Name, "op@x"), 0, 0)
	if err != nil || len(msgs) != 0 {
		t.Fatalf("system line %+v %v", msgs, err)
	}
	if id, _ := e.b.recRooms.keyID(rooms.DirectKey(got.Name, "op@x")); !e.b.recRooms.noRecord(id) {
		t.Fatal("a system line made a record")
	}
}

// A spawned agent never takes a person's handle: the draw skips it.
func TestSpawnSkipsPersonHandles(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{})
	e.b.roomsCfg.Handles = map[string]string{"op@x": "s-aaaaaa"}
	draws := []string{"aaaaaa", "bbbbbb"}
	e.b.drawID = func() (string, error) {
		d := draws[0]
		draws = draws[1:]
		return d, nil
	}
	got := e.spawn(t, `{"template":"session","task":"x"}`)
	if got.Name != "s-bbbbbb" {
		t.Fatalf("drew %s", got.Name)
	}
}

// The page's template list: an operator's only.
func TestTemplateListOperatorOnly(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{})
	if rec := callOperator(t, e.b, http.MethodGet, PathOperatorAgentList+"?registry=1&login=c@x", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("a contact: %d", rec.Code)
	}
	rec := callOperator(t, e.b, http.MethodGet, PathOperatorAgentList+"?registry=1&login=op@x", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"session"`) {
		t.Fatalf("an operator: %d %s", rec.Code, rec.Body)
	}
}

// The page's limit holds under parallel starts: every attempt that passed
// the checks counts, in one step with the check, so 20 at once let exactly
// 10 through to the spawn (most then find the template full, and count).
func TestPageSpawnLimitParallel(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{})
	var wg sync.WaitGroup
	var limited atomic.Int32
	for range 2 * pageSpawnsPerHour {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if code, word := pageSpawn(t, e, `{"login":"op@x","template":"session","task":"x"}`); code == http.StatusTooManyRequests && word == ReasonRateLimited {
				limited.Add(1)
			}
		}()
	}
	wg.Wait()
	if limited.Load() != pageSpawnsPerHour {
		t.Fatalf("%d rate-limited of %d", limited.Load(), 2*pageSpawnsPerHour)
	}
}

// Only pageSpawn takes a login: a spawn that reaches spawnAgent with one
// is refused.
func TestSpawnRefusesALoginPastThePage(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{})
	rec := httptest.NewRecorder()
	e.b.spawnAgent(t.Context(), rec, SpawnRequest{Template: "session", Task: "x", Login: "op@x"}, "test-manager")
	if rec.Code != http.StatusBadRequest || len(e.rt.started) != 0 {
		t.Fatalf("%d, started %v", rec.Code, e.rt.started)
	}
}
