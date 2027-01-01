package agent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/wire"
)

func TestMCPReportStatusSchema(t *testing.T) {
	s := NewMCPServer(MCPConfig{BrokerURL: "http://x", AgentCN: "worker"})
	resp := rpc(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	for _, tl := range resp["result"].(map[string]any)["tools"].([]any) {
		m := tl.(map[string]any)
		if m["name"] != "report_status" {
			continue
		}
		schema := m["inputSchema"].(map[string]any)
		props := schema["properties"].(map[string]any)
		status := props["status"].(map[string]any)
		var enum []string
		for _, v := range status["enum"].([]any) {
			enum = append(enum, v.(string))
		}
		if !slices.Equal(enum, wire.StatusValues) || schema["type"] != "object" {
			t.Fatalf("schema = %v", schema)
		}
		if _, ok := props["message"]; !ok || len(props) != 2 {
			t.Fatalf("properties = %v", props)
		}
		for _, k := range []string{"anyOf", "oneOf", "allOf"} {
			if _, ok := schema[k]; ok {
				t.Fatalf("top-level %s", k)
			}
		}
		return
	}
	t.Fatal("report_status is not listed")
}

func TestMCPReportStatusRefusesBadArgsLocally(t *testing.T) {
	for label, args := range map[string]string{
		"missing":    `{}`,
		"unknown":    `{"status":"working"}`,
		"not string": `{"status":3}`,
		"long":       `{"status":"idle","message":"` + strings.Repeat("x", wire.MaxStatusMessage+1) + `"}`,
	} {
		rejectedLocally(t, label, "report_status", args)
	}
}

func TestMCPReportStatusPostsAndAnswers(t *testing.T) {
	var got wire.StatusReport
	var path string
	refuse := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&got)
		if refuse {
			http.Error(w, "too many status reports", http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	s := NewMCPServer(MCPConfig{BrokerURL: srv.URL, AgentCN: "worker", Client: srv.Client()})
	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"report_status","arguments":{"status":"task_completed","message":"done"}}}`
	if text := rpcText(t, s, call); text != "recorded" {
		t.Fatalf("answer %q", text)
	}
	if path != wire.PathAgentStatus || got != (wire.StatusReport{Status: "task_completed", Message: "done"}) {
		t.Fatalf("posted %+v to %s", got, path)
	}
	refuse = true
	resp := rpc(t, s, call)
	e, _ := resp["error"].(map[string]any)
	if msg, _ := e["message"].(string); !strings.Contains(msg, "too many status reports") {
		t.Fatalf("refusal = %v", resp)
	}
}
