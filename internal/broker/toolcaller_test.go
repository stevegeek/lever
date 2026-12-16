package broker

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// callTool makes a tool call as cn through the gateway and answers the headers
// the tool saw.
func callTool(t *testing.T, b *Broker, cn string, forge http.Header) http.Header {
	t.Helper()
	var seen http.Header
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`)
	}))
	defer up.Close()
	_ = b.reg.Register(regTool("db", up.URL, "read"))
	cap := mintFor(t, b, cn, nil)
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read","arguments":{"table":"A","_capability":"` + cap + `"}}}`
	r := httptest.NewRequest("POST", "/mcp/db/", bytes.NewReader([]byte(body)))
	r.TLS = leafFor(t, b, cn)
	for k, vs := range forge {
		for _, v := range vs {
			r.Header.Add(k, v) // canonical keys, as a server reads them
		}
	}
	w := httptest.NewRecorder()
	h, err := b.gatewayHandler("db")
	if err != nil {
		t.Fatal(err)
	}
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK || seen == nil {
		t.Fatalf("status %d, reached %v", w.Code, seen != nil)
	}
	return seen
}

func TestToolSeesWhoIsCalling(t *testing.T) {
	tree := t.TempDir()
	ws := filepath.Join(tree, "workers", "worker")
	b := New(testConfig(t, withManager("test-manager", "appname"),
		withRuntime(&fakeRuntime{}, WorkerSpec{Name: "worker", WorkspaceSubdir: "workers/worker", HostWorkspace: ws, TicketDir: "/run/user/1/worker"}),
		func(c *Config) { c.Dispatch.Tree = tree }))
	forged := http.Header{"X-Lever-Agent": {"manager"}, "X-Lever-Template": {"admin"}, "X-Lever-Workspace": {"/etc"}}

	// A configured worker: its name and workspace, no template, and nothing
	// the agent put in those headers.
	got := callTool(t, b, "worker", forged)
	if got.Get(headerAgent) != "worker" || got.Get(headerWorkspace) != ws || got.Get(headerTemplate) != "" {
		t.Fatalf("worker: %v", got)
	}
	// The manager's workspace is the instance tree.
	got = callTool(t, b, "test-manager", forged)
	if got.Get(headerAgent) != "test-manager" || got.Get(headerWorkspace) != tree || got.Get(headerTemplate) != "" {
		t.Fatalf("manager: %v", got)
	}
	// A spawned agent also names its template.
	sp := sessionTemplate(tree)
	b.workers.mu.Lock()
	b.workers.templates["session"] = sp
	b.workers.records["s1"] = &AgentRecord{Name: "s1", Template: "session", State: AgentActive, Dir: "sessions/s1"}
	b.workers.mu.Unlock()
	b.workers.put(sp.Worker("s1"))
	got = callTool(t, b, "s1", forged)
	if got.Get(headerAgent) != "s1" || got.Get(headerTemplate) != "session" || got.Get(headerWorkspace) != filepath.Join(tree, "sessions", "s1") {
		t.Fatalf("spawned: %v", got)
	}
}

func TestSetIfPlainLeavesOutWhatAHeaderCannotCarry(t *testing.T) {
	h := http.Header{}
	setIfPlain(h, "X-A", "")
	setIfPlain(h, "X-B", "bad\nvalue")
	setIfPlain(h, "X-C", "/home/me/ws é")
	if h.Get("X-A") != "" || h.Get("X-B") != "" || h.Get("X-C") != "/home/me/ws é" {
		t.Fatalf("%v", h)
	}
}

// An agent cannot drop the caller headers with a Connection header, nor
// forge them under a name a CGI-style backend reads the same.
func TestToolCallerHeadersSurviveConnectionAndUnderscores(t *testing.T) {
	tree := t.TempDir()
	ws := filepath.Join(tree, "workers", "worker")
	b := New(testConfig(t, withManager("test-manager", "appname"),
		withRuntime(&fakeRuntime{}, WorkerSpec{Name: "worker", WorkspaceSubdir: "workers/worker", HostWorkspace: ws, TicketDir: "/run/user/1/worker"}),
		func(c *Config) { c.Dispatch.Tree = tree }))
	got := callTool(t, b, "worker", http.Header{
		"Connection":        {"X-Lever-Agent, X-Lever-Template, X-Lever-Workspace"},
		"X_Lever_Agent":     {"manager"},
		"X_lever_workspace": {"/etc"},
		"X-Lever_Template":  {"admin"},
	})
	if got.Get(headerAgent) != "worker" || got.Get(headerWorkspace) != ws {
		t.Fatalf("the headers were dropped: %v", got)
	}
	for name := range got {
		if strings.Contains(name, "_") {
			t.Errorf("a forged name reached the tool: %s", name)
		}
	}
}
