package agent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stevegeek/lever/internal/wire"
)

// chat_send posts exactly to and text to /chat/send and returns the
// broker's JSON unchanged, a refusal included.
func TestChatSendReturnsTheBrokersAnswer(t *testing.T) {
	for _, answer := range []string{`{"ok":true,"id":"0123456789abcdef0123456789abcdef"}`, `{"ok":false,"reason":"limit","note":"wait","next_allowed_at":"2026-12-12T10:00:00Z"}`} {
		var got map[string]any
		var path string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path = r.URL.Path
			_ = json.NewDecoder(r.Body).Decode(&got)
			_, _ = w.Write([]byte(answer))
		}))
		s := NewMCPServer(MCPConfig{BrokerURL: srv.URL, AgentCN: "worker", Client: srv.Client()})
		text := rpcText(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"chat_send","arguments":{"to":" C@x ","text":" hi\n","extra":"no"}}}`)
		srv.Close()
		if path != wire.PathChatSend || len(got) != 2 || got["to"] != " C@x " || got["text"] != " hi\n" {
			t.Fatalf("posted %s %v, want to and text unchanged and nothing else", path, got)
		}
		if strings.TrimSpace(text) != answer {
			t.Fatalf("result %q, want %q", text, answer)
		}
	}
}

// Missing to or text is invalid parameters (-32602), never a broker call.
func TestChatSendNeedsToAndText(t *testing.T) {
	s := NewMCPServer(MCPConfig{BrokerURL: "http://127.0.0.1:1", AgentCN: "worker"})
	for _, args := range []string{`{}`, `{"to":"c@x"}`, `{"text":"hi"}`, `{"to":"","text":"hi"}`, `{"to":"c@x","text":7}`} {
		resp := rpc(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"chat_send","arguments":`+args+`}}`)
		e, ok := resp["error"].(map[string]any)
		if !ok || e["code"].(float64) != -32602 {
			t.Fatalf("args %s: response %v, want a -32602 error", args, resp)
		}
	}
}

// contacts returns the broker's list unchanged.
func TestContactsReturnsTheBrokersAnswer(t *testing.T) {
	answer := `{"contacts":[{"login":"op@x","tier":"operator","can_send":true,"open":0}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != wire.PathContacts {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()
	s := NewMCPServer(MCPConfig{BrokerURL: srv.URL, AgentCN: "worker", Client: srv.Client()})
	if text := rpcText(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"contacts","arguments":{}}}`); strings.TrimSpace(text) != answer {
		t.Fatalf("result %q", text)
	}
}

// The tool list has contacts and chat_send, each a plain object schema,
// and no contact_message.
func TestToolsListHasChatSend(t *testing.T) {
	s := NewMCPServer(MCPConfig{BrokerURL: "http://127.0.0.1:1", AgentCN: "worker"})
	resp := rpc(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	tools := resp["result"].(map[string]any)["tools"].([]any)
	found := map[string]map[string]any{}
	for _, tl := range tools {
		m := tl.(map[string]any)
		found[m["name"].(string)] = m
	}
	if _, ok := found["contact_message"]; ok {
		t.Fatal("contact_message is still listed")
	}
	cs, ok := found["chat_send"]
	if !ok || found["contacts"] == nil {
		t.Fatalf("tools: %v", found)
	}
	schema := cs["inputSchema"].(map[string]any)
	props := schema["properties"].(map[string]any)
	if schema["type"] != "object" || len(props) != 2 || props["to"] == nil || props["text"] == nil {
		t.Fatalf("chat_send schema %v", schema)
	}
	for _, k := range []string{"anyOf", "oneOf", "allOf"} {
		if _, bad := schema[k]; bad {
			t.Fatalf("chat_send schema has %s", k)
		}
	}
}
