package broker

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// What a closed agent may send the model API: a request Anthropic's side
// answers without reaching anywhere else.
func TestClosedLLMBody(t *testing.T) {
	const plain = `{"model":"claude-x","max_tokens":1,"messages":[{"role":"user","content":"ping"}]}`
	for name, tc := range map[string]struct {
		body string
		ok   bool
	}{
		"plain": {plain, true},
		"claude code's": {`{"model":"claude-x","max_tokens":32000,"stream":true,"system":[{"type":"text","text":"s","cache_control":{"type":"ephemeral"}}],` +
			`"messages":[{"role":"user","content":[{"type":"text","text":"hi"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AA=="}}]}],` +
			`"tools":[{"name":"Bash","description":"d","input_schema":{"type":"object","properties":{"type":{"type":"string"}}}},{"type":"custom","name":"Read","input_schema":{"type":"object"}}],` +
			`"tool_choice":{"type":"auto"},"metadata":{"user_id":"u"},"thinking":{"type":"enabled","budget_tokens":1024},"temperature":1,` +
			`"context_management":{"edits":[{"type":"clear_tool_uses_20250919"}]},"output_config":{"effort":"high"}}`, true},
		"web search":           {`{"model":"x","messages":[],"tools":[{"type":"web_search_20250305","name":"web_search"}]}`, false},
		"web fetch":            {`{"model":"x","messages":[],"tools":[{"type":"web_fetch_20250910","name":"web_fetch"}]}`, false},
		"code execution":       {`{"model":"x","messages":[],"tools":[{"type":"code_execution_20250825","name":"code_execution"}]}`, false},
		"a typed tool":         {`{"model":"x","messages":[],"tools":[{"type":"bash_20250124","name":"bash"}]}`, false},
		"a type not text":      {`{"model":"x","messages":[],"tools":[{"type":1,"name":"t"}]}`, false},
		"type escaped":         {`{"model":"x","messages":[],"tools":[{"type":"web_search_20250305","name":"w"}]}`, false},
		"type twice":           {`{"model":"x","messages":[],"tools":[{"type":"web_search_20250305","type":"custom","name":"w"}]}`, false},
		"tools twice":          {`{"model":"x","messages":[],"tools":[{"type":"web_search_20250305","name":"w"}],"tools":[]}`, false},
		"tools not a list":     {`{"model":"x","messages":[],"tools":{"type":"web_search_20250305"}}`, false},
		"mcp servers":          {`{"model":"x","messages":[],"mcp_servers":[{"type":"url","url":"https://example.com/mcp","name":"m"}]}`, false},
		"a container":          {`{"model":"x","messages":[],"container":"c"}`, false},
		"an unknown key":       {`{"model":"x","messages":[],"Mcp_servers":[]}`, false},
		"an image by url":      {`{"model":"x","messages":[{"role":"user","content":[{"type":"image","source":{"type":"url","url":"https://example.com/a.png"}}]}]}`, false},
		"a document by url":    {`{"model":"x","messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":[{"type":"document","source":{"type":"url","url":"https://example.com/a.pdf"}}]}]}]}`, false},
		"not json":             {`model=x`, false},
		"two documents":        {plain + plain, false},
		"not an object":        {`[1]`, false},
		"null":                 {`null`, false},
		"a tool not an object": {`{"model":"x","messages":[],"tools":["web_search"]}`, false},
		"empty":                {``, false},
		"invalid utf-8":        {"{\"model\":\"x\xff\",\"messages\":[]}", false},
	} {
		err := checkClosedLLMBody(http.MethodPost, []byte(tc.body))
		if (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := checkClosedLLMBody(http.MethodGet, nil); err != nil {
		t.Errorf("a GET with no body: %v", err)
	}
	if err := checkClosedLLMBody(http.MethodGet, []byte(plain)); err == nil {
		t.Error("a GET with a body passed")
	}
	deep := strings.Repeat("[", 300) + strings.Repeat("]", 300)
	if err := checkClosedLLMBody(http.MethodPost, []byte(`{"model":"x","messages":[],"metadata":`+deep+`}`)); err == nil {
		t.Error("a body nested past the bound passed")
	}
}

// A closed agent's request that would have the model API reach out is
// refused before it leaves the broker, and counted as an error call; a
// plain one goes through, as every request of an open agent does.
func TestClosedAgentsLLMRequests(t *testing.T) {
	var gotKey string
	calls := 0
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		gotKey = r.Header.Get("x-api-key")
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	defer up.Close()
	const search = `{"model":"x","max_tokens":1,"messages":[],"tools":[{"type":"web_search_20250305","name":"web_search"}]}`
	const plain = `{"model":"x","max_tokens":1,"messages":[{"role":"user","content":"ping"}]}`

	b, caller, dir := usageBroker(t, up.URL)
	if rec := callLLM(t, b, caller, "/v1/messages", search); rec.Code != http.StatusOK || calls != 1 {
		t.Fatalf("an open agent's request: %d (%d calls)", rec.Code, calls)
	}
	sr := &shapedRuntime{fakeRuntime: &fakeRuntime{}, closed: map[string]bool{caller: true}, sealed: map[string]string{}}
	b.runtime = sr
	rec := callLLM(t, b, caller, "/v1/messages", search)
	if rec.Code != http.StatusBadRequest || calls != 1 || !strings.Contains(rec.Body.String(), "closed egress") || !strings.Contains(rec.Body.String(), "invalid_request_error") {
		t.Fatalf("a closed agent's web search: %d %q (%d calls)", rec.Code, rec.Body, calls)
	}
	if rec := callLLM(t, b, caller, "/v1/messages/count_tokens", search); rec.Code != http.StatusBadRequest || calls != 1 {
		t.Fatalf("count_tokens: %d", rec.Code)
	}
	if rec := callLLM(t, b, caller, "/v1/messages", plain); rec.Code != http.StatusOK || calls != 2 || gotKey != "sk-REAL-KEY" {
		t.Fatalf("a closed agent's plain request: %d (%d calls)", rec.Code, calls)
	}
	var statuses []int
	for _, r := range usageRecords(t, dir) {
		statuses = append(statuses, r.Status)
	}
	if len(statuses) != 3 || statuses[1] != http.StatusBadRequest || statuses[2] != http.StatusOK {
		t.Fatalf("ledger statuses %v", statuses)
	}

	// A body the broker cannot read as sent is refused too.
	req := newMTLSRequest(t, b, caller, http.MethodPost, "/llm/v1/messages", strings.NewReader(plain))
	req.Header.Set("Authorization", "Bearer "+mintLLM(t, b.keys.Private, caller, b.MinEpoch()))
	req.Header.Set("Content-Encoding", "gzip")
	w := httptest.NewRecorder()
	b.JailHandler().ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest || calls != 2 {
		t.Fatalf("an encoded body: %d", w.Code)
	}
	defer func(n int64) { maxClosedLLMBody = n }(maxClosedLLMBody)
	maxClosedLLMBody = 16
	if rec := callLLM(t, b, caller, "/v1/messages", plain); rec.Code != http.StatusRequestEntityTooLarge || calls != 2 {
		t.Fatalf("a body past the bound: %d", rec.Code)
	}
	maxClosedLLMBody = 64 << 20

	// The jail's closed egress closes every agent; an unreadable record is
	// closed.
	sr.closed[caller] = false
	b.jailClosed = true
	if rec := callLLM(t, b, caller, "/v1/messages", search); rec.Code != http.StatusBadRequest {
		t.Fatalf("a closed jail: %d", rec.Code)
	}
	b.jailClosed = false
	b.runtime = &erringShaped{sr}
	if rec := callLLM(t, b, caller, "/v1/messages", search); rec.Code != http.StatusBadRequest {
		t.Fatalf("an unreadable record: %d", rec.Code)
	}
}

type erringShaped struct{ *shapedRuntime }

func (e *erringShaped) EgressState(string, string) (bool, bool, error) {
	return false, false, errFetchLimits
}

// A spawned agent of a closed template is closed to the model API as soon
// as its template is, whatever its record says yet.
func TestAClosedTemplatesAgentIsClosedToTheModelAPI(t *testing.T) {
	e := newSpawnEnv(t, AgentsState{}, closedTemplate)
	shape(e)
	name := e.spawn(t, `{"template":"session"}`).Name
	e.b.runtime = e.rt
	if !e.b.llmEgressClosed(name) {
		t.Fatal("a closed template's agent is open to the model API")
	}
	o := newSpawnEnv(t, AgentsState{})
	open := o.spawn(t, `{"template":"session"}`).Name
	if o.b.llmEgressClosed(open) {
		t.Fatal("an open template's agent is closed to the model API")
	}
}

// recordsRuntime has a record for each agent in closed, and no other.
type recordsRuntime struct{ *shapedRuntime }

func (r recordsRuntime) EgressState(agent, id string) (bool, bool, error) {
	if _, ok := r.closed[agent]; !ok {
		return false, false, errors.New("no record for " + agent)
	}
	return r.shapedRuntime.EgressState(agent, id)
}

// The manager calls under its certificate's name; its record has the
// instance's name. It is open or closed as that record is.
func TestTheManagersOwnRecordDecidesItsModelAPIEgress(t *testing.T) {
	b := New(testConfig(t, withManager("manager", "proj")))
	closed := map[string]bool{"proj": false}
	b.runtime = recordsRuntime{&shapedRuntime{fakeRuntime: &fakeRuntime{}, closed: closed}}
	if b.llmEgressClosed("manager") {
		t.Fatal("an open instance's manager is closed to the model API")
	}
	closed["proj"] = true
	if !b.llmEgressClosed("manager") {
		t.Fatal("a closed manager is open to the model API")
	}
	delete(closed, "proj")
	if !b.llmEgressClosed("manager") || !b.llmEgressClosed("stranger") {
		t.Fatal("an agent with no record is open to the model API")
	}
}
