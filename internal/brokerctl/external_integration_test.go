package brokerctl

// The external-tool path end to end: config with a fine ("docs-search") and
// a coarse ("tasks") external tool, BuildBroker, broker.New, ServeListeners,
// and agents minting via /request and calling through /mcp/<name>/ over mTLS
// to plain httptest MCP servers the broker did not spawn.
//
// Coarse token: any MCP call allowed and the token stripped. Fine token: the
// declared op allowed. /request denies an agent with no grant. The wildcard
// cannot be minted for, nor satisfy, a fine tool.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/broker"
	"github.com/stevegeek/lever/v2/internal/cap/ca"
	"github.com/stevegeek/lever/v2/internal/cap/token"
	"github.com/stevegeek/lever/v2/internal/config"
	"github.com/stevegeek/lever/v2/internal/state"
)

// fakeMCP is a plain MCP server that records the last body and answers OK.
func fakeMCP(t *testing.T, lastBody *string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		*lastBody = string(b)
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`)
	}))
}

func requestToken(t *testing.T, client *http.Client, jailURL, tool, op string) (int, string) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"tool": tool, "op": op})
	resp, err := client.Post(jailURL+"/request", "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatalf("/request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, ""
	}
	var cr struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&cr); err != nil {
		t.Fatalf("decode /request: %v", err)
	}
	return resp.StatusCode, cr.Token
}

func mcpCall(t *testing.T, client *http.Client, jailURL, gatewayTool, mcpTool, tok string) int {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": mcpTool, "arguments": map[string]any{"q": "x", "_capability": tok}},
	})
	resp, err := client.Post(jailURL+"/mcp/"+gatewayTool+"/", "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatalf("mcp call: %v", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

func TestExternalToolsIntegration(t *testing.T) {
	var dtBody, thBody string
	dtSrv := fakeMCP(t, &dtBody) // fine: docs-search
	defer dtSrv.Close()
	thSrv := fakeMCP(t, &thBody) // coarse: tasks
	defer thSrv.Close()
	dtBackend := strings.TrimPrefix(dtSrv.URL, "http://")
	thBackend := strings.TrimPrefix(thSrv.URL, "http://")

	// manager: coarse tasks; worker: fine docs-search/search ONLY.
	work := t.TempDir()
	if err := os.MkdirAll(filepath.Join(work, "tree"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgYAML := fmt.Sprintf(`name: extinteg
backend: orbstack
tree: tree
manager:
  obtain:
    - {tool: tasks, op: "*"}
workers:
  - name: worker
    dir: w
    obtain:
      - {tool: docs-search, op: search}
broker:
  api_key_file: key
  jail_port: 0
  admin_port: 0
  tools:
    - name: docs-search
      external: true
      backend: %q
      operations:
        - {name: search}
    - name: tasks
      external: true
      backend: %q
      gate: coarse
`, dtBackend, thBackend)
	cfgPath := filepath.Join(work, config.CanonicalName)
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(cfgPath), "key"), []byte("sk-test"), 0o600); err != nil {
		t.Fatal(err)
	}
	app, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}

	st := state.ForConfig(work)
	kp, caInst, err := EnsureKeys(st)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := BuildBroker(app, kp, caInst, ca.NewTicketStore())
	if err != nil {
		t.Fatalf("BuildBroker: %v", err)
	}
	b := broker.New(cfg)

	jailLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	adminLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	jailURL := "https://" + jailLn.Addr().String()
	certSrc, err := caInst.NewServerCertSource(serverName, []string{serverName}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serveErr := make(chan error, 1)
	go func() { serveErr <- b.ServeListeners(ctx, jailLn, adminLn, nil, nil, certSrc) }()

	manager := workerClient(t, caInst, workerCert(t, caInst, "manager"))
	worker := workerClient(t, caInst, workerCert(t, caInst, "worker"))

	// 1. Coarse: manager mints {tasks,"*"} and calls an ARBITRARY MCP tool.
	code, thTok := requestToken(t, manager, jailURL, "tasks", "*")
	if code != http.StatusOK || thTok == "" {
		t.Fatalf("manager mint tasks/*: status %d", code)
	}
	if got := mcpCall(t, manager, jailURL, "tasks", "add-todo", thTok); got != http.StatusOK {
		t.Fatalf("coarse call = %d, want 200", got)
	}
	if thBody == "" || strings.Contains(thBody, "_capability") {
		t.Fatalf("upstream must be reached WITHOUT the token; got %q", thBody)
	}

	// 2. Fine: worker mints {docs-search,search} and calls it.
	code, dtTok := requestToken(t, worker, jailURL, "docs-search", "search")
	if code != http.StatusOK || dtTok == "" {
		t.Fatalf("worker mint docs-search/search: status %d", code)
	}
	if got := mcpCall(t, worker, jailURL, "docs-search", "search", dtTok); got != http.StatusOK {
		t.Fatalf("fine call = %d, want 200", got)
	}
	if dtBody == "" || strings.Contains(dtBody, "_capability") {
		t.Fatalf("upstream must be reached WITHOUT the token; got %q", dtBody)
	}

	// 3. Absent grant: worker has NO grant on tasks — mint is denied.
	if code, _ := requestToken(t, worker, jailURL, "tasks", "*"); code != http.StatusForbidden {
		t.Fatalf("worker mint tasks/* = %d, want 403 (no grant = no access)", code)
	}

	// 4a. Wildcard mint against a fine tool is denied (no grant AND no "*" op).
	if code, _ := requestToken(t, manager, jailURL, "docs-search", "*"); code != http.StatusForbidden {
		t.Fatalf("manager mint docs-search/* = %d, want 403 (wildcard only on coarse)", code)
	}
	// 4b. Even a broker-key-signed wildcard token cannot satisfy a fine tool.
	forged, err := token.Mint(kp.Private, token.Grant{
		Agent: "worker", Capability: token.Capability{Tool: "docs-search", Operation: "*"},
		Expiry: time.Now().Add(time.Hour), Epoch: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	dtBody = ""
	if got := mcpCall(t, worker, jailURL, "docs-search", "search",
		base64.RawURLEncoding.EncodeToString(forged)); got != http.StatusForbidden {
		t.Fatalf("wildcard token on fine tool = %d, want 403", got)
	}
	if dtBody != "" {
		t.Fatal("SECURITY: fine upstream reached on a wildcard token")
	}

	// 5. Discovery: both external tools appear in /tools (what lever-agent
	// boot walks to `claude mcp add` each gateway route).
	resp, err := worker.Get(jailURL + "/tools")
	if err != nil {
		t.Fatalf("/tools: %v", err)
	}
	var tl struct {
		Tools []string `json:"tools"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tl); err != nil {
		t.Fatalf("decode /tools: %v", err)
	}
	resp.Body.Close()
	listed := map[string]bool{}
	for _, n := range tl.Tools {
		listed[n] = true
	}
	if !listed["docs-search"] || !listed["tasks"] {
		t.Fatalf("/tools = %v, want docs-search + tasks listed", tl.Tools)
	}

	cancel()
	if err := <-serveErr; err != nil {
		t.Fatalf("serve: %v", err)
	}
}
