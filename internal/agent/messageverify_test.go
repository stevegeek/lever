package agent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/wire"
)

// TestMCPMessageVerifyPostsTheRef: message_verify posts only the ref to
// /message/verify and surfaces the broker's answer verbatim.
func TestMCPMessageVerifyPostsTheRef(t *testing.T) {
	var got map[string]any
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&got)
		_ = json.NewEncoder(w).Encode(wire.MessageVerifyResponse{Result: wire.VerifyWeb,
			Messages: []wire.VerifiedMessage{{Source: wire.VerifyWeb, Handle: "op", Tier: "operator", Text: "done"}}})
	}))
	defer srv.Close()
	s := NewMCPServer(MCPConfig{BrokerURL: srv.URL, AgentCN: "manager", Client: srv.Client()})
	text := rpcText(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"message_verify","arguments":{"timestamp":"2026-09-28T10:15:02Z","from":"user:dev@localhost","ref":" 0123456789abcdef0123456789abcdef "}}}`)
	if path != wire.PathMessageVerify || len(got) != 1 || got["ref"] != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("posted %s %v, want only the trimmed ref", path, got)
	}
	if !strings.Contains(text, `"result":"web"`) || !strings.Contains(text, `"tier":"operator"`) {
		t.Fatalf("result = %q, want the broker's answer", text)
	}
}

// TestMCPMessageVerifyNeedsARef: a call without a ref, an old skill's
// timestamp and from included, is a local argument error (-32602), never a
// broker call.
func TestMCPMessageVerifyNeedsARef(t *testing.T) {
	s := NewMCPServer(MCPConfig{BrokerURL: "http://127.0.0.1:1", AgentCN: "manager"})
	for _, args := range []string{`{"timestamp":"2026-09-28T10:15:02Z","from":"user:op"}`, `{"ref":"  "}`, `{"ref":7}`, `{}`} {
		resp := rpc(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"message_verify","arguments":`+args+`}}`)
		e, ok := resp["error"].(map[string]any)
		if !ok || e["code"].(float64) != -32602 {
			t.Fatalf("args %s: response %v, want a -32602 error", args, resp)
		}
	}
}

// TestMCPToolsListAdvertisesMessageVerify: message_verify is listed with a
// plain object schema (a top-level combinator makes Claude Code drop the
// tool) that requires ref and offers nothing else; chat_verify is gone.
func TestMCPToolsListAdvertisesMessageVerify(t *testing.T) {
	s := NewMCPServer(MCPConfig{BrokerURL: "http://x", AgentCN: "manager"})
	resp := rpc(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	seen := false
	for _, tl := range resp["result"].(map[string]any)["tools"].([]any) {
		m := tl.(map[string]any)
		name, _ := m["name"].(string)
		if name == "chat_verify" {
			t.Fatal("chat_verify is still listed")
		}
		if name != "message_verify" {
			continue
		}
		seen = true
		schema := m["inputSchema"].(map[string]any)
		if schema["type"] != "object" {
			t.Fatal("schema is not an object")
		}
		for _, bad := range []string{"anyOf", "oneOf", "allOf"} {
			if _, has := schema[bad]; has {
				t.Fatalf("schema has a top-level %s (Claude Code drops such tools, #24)", bad)
			}
		}
		props := schema["properties"].(map[string]any)
		if _, ok := props["ref"]; !ok || len(props) != 1 {
			t.Fatalf("properties = %v, want ref only", props)
		}
		if req, _ := schema["required"].([]any); len(req) != 1 || req[0] != "ref" {
			t.Fatalf("required = %v, want [ref]", schema["required"])
		}
	}
	if !seen {
		t.Fatal("message_verify is not listed")
	}
	resp = rpc(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"chat_verify","arguments":{"ref":"0123456789abcdef0123456789abcdef"}}}`)
	if _, ok := resp["error"]; !ok {
		t.Fatalf("chat_verify still answers: %v", resp)
	}
}
