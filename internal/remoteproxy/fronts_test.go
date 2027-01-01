package remoteproxy

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/config"
)

const exeHeader = "X-ExeDev-Email"

// frontProbe GETs the chat page. With no AllowedUsers, chatOp is allowed
// and sent in the default header.
func frontProbe(t *testing.T, cfg Config, host string, hdr http.Header) int {
	t.Helper()
	if cfg.ServeHost == "" {
		cfg.ServeHost = testServeHost
	}
	cfg.ChatAgent = "boss"
	req := proxyRequest("GET", chatPagePath, nil)
	if cfg.AllowedUsers == nil {
		cfg.AllowedUsers = []string{chatOp}
		req.Header.Set("Tailscale-User-Login", chatOp)
	}
	if host != "" {
		req.Host = host
	}
	for k, vs := range hdr {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	rw := httptest.NewRecorder()
	newTestHandler(cfg).ServeHTTP(rw, req)
	return rw.Code
}

// The configured header decides allowed_users; a client-added
// Tailscale-User-Login is just another header.
func TestIdentityHeaderDecidesAllowedUsers(t *testing.T) {
	cfg := Config{IdentityHeader: exeHeader, AllowedUsers: []string{"me@example.com"}}
	for _, tc := range []struct {
		name string
		hdr  http.Header
		want int
	}{
		{"the configured header, allowed", http.Header{exeHeader: {"me@example.com"}}, 200},
		{"lowercase on the wire is the same header", http.Header{"x-exedev-email": {"me@example.com"}}, 200},
		{"the configured header, another login", http.Header{exeHeader: {"z@example.com"}}, 403},
		{"no header", nil, 403},
		{"only Tailscale's header", http.Header{"Tailscale-User-Login": {"me@example.com"}}, 403},
		{"the header twice", http.Header{exeHeader: {"me@example.com", "z@example.com"}}, 403},
		{"the header twice, forged second", http.Header{exeHeader: {"z@example.com", "me@example.com"}}, 403},
		{"a comma-joined value", http.Header{exeHeader: {"me@example.com, z@example.com"}}, 403},
		{"a comma-joined value, no space", http.Header{exeHeader: {"z@example.com,me@example.com"}}, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if status := frontProbe(t, cfg, "", tc.hdr); status != tc.want {
				t.Fatalf("status = %d, want %d", status, tc.want)
			}
		})
	}
}

// With the default header too: the first value is allowed, so only the
// comma rule can refuse.
func TestDefaultHeaderRefusesCommaJoinedLogin(t *testing.T) {
	for _, v := range []string{"a@github,b@github", "b@github, a@github"} {
		var lines []AuditLine
		h := newTestHandler(Config{ServeHost: testServeHost, ChatAgent: "boss",
			AllowedUsers: []string{"a@github", "a@github,b@github", "b@github, a@github"}, Audit: func(l AuditLine) { lines = append(lines, l) }})
		req := proxyRequest("GET", chatPagePath, nil)
		req.Header.Set("Tailscale-User-Login", v)
		rw := httptest.NewRecorder()
		h.ServeHTTP(rw, req)
		if rw.Code != http.StatusForbidden {
			t.Fatalf("%q: status = %d; want 403", v, rw.Code)
		}
		if !strings.Contains(rw.Body.String(), "comma-joined") || len(lines) != 1 || lines[0].Decision != DecisionDenyUser {
			t.Fatalf("%q: want the comma-joined denial, got %q / %+v", v, rw.Body.String(), lines)
		}
	}
}

// TestIdentityHeaderIsTheLogin: the configured header names the login the
// page is built for; a client's Tailscale-User-Login beside it counts for
// nothing.
func TestIdentityHeaderIsTheLogin(t *testing.T) {
	h := newTestHandler(Config{ServeHost: testServeHost, ChatAgent: "boss",
		IdentityHeader: exeHeader, AllowedUsers: []string{"me@example.com", "someone-else@github"}})
	req := proxyRequest("GET", chatAgentsPath, nil)
	req.Header.Set(exeHeader, "me@example.com")
	req.Header.Set("Tailscale-User-Login", "someone-else@github")
	rw := httptest.NewRecorder()
	h.ServeHTTP(rw, req)
	if rw.Code != 200 || !strings.Contains(rw.Body.String(), `"login":"me@example.com"`) {
		t.Fatalf("status = %d, body %s; want the list of me@example.com", rw.Code, rw.Body)
	}
}

// X-Forwarded-Host is ignored unless opted in: a rebound page could name
// base_url's host in it.
func TestForwardedHostIgnoredByDefault(t *testing.T) {
	for _, host := range []string{"internal-name:8445", "10.1.2.3:9000", "127.0.0.1"} {
		// An IP-literal Host is the case the opt-in would admit.
		status := frontProbe(t, Config{ListenPort: 8445}, host,
			http.Header{"X-Forwarded-Host": {testServeHost}})
		if status != http.StatusForbidden {
			t.Fatalf("Host %s: status = %d; X-Forwarded-Host must not replace Host by default", host, status)
		}
	}
	for _, xfh := range [][]string{{"a.example", "b.example"}, {"a.example, b.example"}} {
		if status := frontProbe(t, Config{ListenPort: 8445}, "", http.Header{"X-Forwarded-Host": xfh}); status != 200 {
			t.Fatalf("X-Forwarded-Host %q with the flag off: status %d, want 200", xfh, status)
		}
	}
}

func TestForwardedHostOptIn(t *testing.T) {
	cfg := Config{ListenPort: 8445, TrustForwardedHost: true}
	for _, tc := range []struct {
		name, host string
		hdr        http.Header
		want       int
	}{
		{"front rewrote Host to an IP, passes the original", "10.1.2.3:9000", http.Header{"X-Forwarded-Host": {testServeHost}}, 200},
		{"front rewrote Host to a bare IP", "127.0.0.1", http.Header{"X-Forwarded-Host": {testServeHost}}, 200},
		{"front rewrote Host to an IPv6 literal", "[::1]:9000", http.Header{"X-Forwarded-Host": {testServeHost}}, 200},
		{"forwarded host is judged like Host, case-insensitively", "127.0.0.1", http.Header{"X-Forwarded-Host": {"MAC.ts.net"}}, 200},
		{"forwarded host names another site", "127.0.0.1", http.Header{"X-Forwarded-Host": {"evil.example"}}, 403},
		{"two forwarded hosts", "127.0.0.1", http.Header{"X-Forwarded-Host": {testServeHost, "evil.example"}}, 403},
		{"comma-joined forwarded hosts", "127.0.0.1", http.Header{"X-Forwarded-Host": {"evil.example, " + testServeHost}}, 403},
		{"rebound name with a forged forwarded host", "evil.example:8445", http.Header{"X-Forwarded-Host": {testServeHost}}, 403},
		{"localhost is a name, not an IP", "localhost:8445", http.Header{"X-Forwarded-Host": {testServeHost}}, 403},
		{"a rewritten name is not supported", "internal-name:8445", http.Header{"X-Forwarded-Host": {testServeHost}}, 403},
		{"no header, loopback probe", "127.0.0.1:8445", nil, 200},
		{"no header, base_url host", testServeHost, nil, 200},
		{"no header, rebound name", "evil.example", nil, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if status := frontProbe(t, cfg, tc.host, tc.hdr); status != tc.want {
				t.Fatalf("status = %d, want %d", status, tc.want)
			}
		})
	}
}

func TestBindHostAdmittedOnlyOnItsPort(t *testing.T) {
	cfg := Config{ListenPort: 8445, BindHost: "10.0.0.5"}
	for host, want := range map[string]int{
		"10.0.0.5:8445":  200,
		"10.0.0.5:9999":  403,
		"10.0.0.5":       403,
		"10.0.0.6:8445":  403,
		"127.0.0.1:8445": 200,
		"evil.example":   403,
	} {
		t.Run(host, func(t *testing.T) {
			if status := frontProbe(t, cfg, host, nil); status != want {
				t.Fatalf("Host %q → %d, want %d", host, status, want)
			}
		})
	}
	if status := frontProbe(t, Config{ListenPort: 8445}, "10.0.0.5:8445", nil); status != http.StatusForbidden {
		t.Fatalf("a bind address must not be admitted when the proxy is not bound to it, got %d", status)
	}
	if status := frontProbe(t, Config{ListenPort: 8445, BindHost: "0.0.0.0"}, "0.0.0.0:8445", nil); status != http.StatusForbidden {
		t.Fatalf("0.0.0.0 must never be an admitted Host, got %d", status)
	}
}

// A header a browser, any hop or display settings could choose
// must be refused by config as the identity header.
func TestConfigRefusesStrippedIdentityHeaders(t *testing.T) {
	for _, h := range []string{"Authorization", "Cookie", "X-Forwarded-User-Email", "X-Goog-Iap-Jwt-Assertion", "X-Api-Key",
		"Tailscale-User-Name", "Tailscale-User-Profile-Pic"} {
		dir := t.TempDir()
		p := writeLeverYAML(t, dir, "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\nremote:\n  enabled: true\n"+
			"  base_url: \"https://h.ts.net\"\n  identity_header: "+h+"\n")
		if _, err := config.LoadNoHostChecks(p); err == nil || !strings.Contains(err.Error(), "identity_header") {
			t.Fatalf("config accepted identity_header %s (err=%v)", h, err)
		}
	}
}

func TestListenProxyBind(t *testing.T) {
	port := freeTCPPort(t)
	ln, err := listenProxy("", port, false)
	if err != nil {
		t.Fatalf("default bind: %v", err)
	}
	if !ln.Addr().(*net.TCPAddr).IP.IsLoopback() {
		t.Fatalf("default bind is %s, want loopback", ln.Addr())
	}
	_ = ln.Close()

	ln, err = listenProxy("127.0.0.1", port, false)
	if err != nil {
		t.Fatalf("explicit loopback: %v", err)
	}
	_ = ln.Close()

	if _, err := listenProxy("0.0.0.0", port, false); err == nil {
		t.Fatal("a non-loopback bind without the acknowledgement must be refused")
	}
	if _, err := listenProxy("localhost", port, true); err == nil {
		t.Fatal("a hostname bind must be refused")
	}
	ln, err = listenProxy("0.0.0.0", port, true)
	if err != nil {
		t.Fatalf("acknowledged wildcard: %v", err)
	}
	_ = ln.Close()
}

// writeLeverYAML writes body as a lever.yaml, with a key file beside it.
func writeLeverYAML(t *testing.T, dir, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "tree"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "key"), []byte("sk-test"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "lever.yaml")
	if err := os.WriteFile(p, []byte(body+"broker:\n  api_key_file: key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func freeTCPPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}
