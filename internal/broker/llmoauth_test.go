package broker

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func oauthBroker(t *testing.T, upstream string) (*Broker, string, string) {
	t.Helper()
	f := filepath.Join(t.TempDir(), "oauth-token")
	if err := os.WriteFile(f, []byte("sk-ant-oat01-REAL\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b := New(testConfig(t, func(c *Config) { c.LLM = LLMConfig{OAuthTokenFile: f, Upstream: upstream} }))
	return b, "worker", f
}

// With oauth_token_file the proxy sends the subscription token as the
// bearer with the OAuth beta, passes only the allowlisted request headers,
// strips the capability, and returns only the allowlisted answer headers.
func TestLLMProxyOAuth(t *testing.T) {
	var got http.Header
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Set-Cookie", "session=subscription")
		w.Header().Set("Anthropic-Ratelimit-Unified-Status", "allowed")
		w.Header().Set("Anthropic-Organization-Id", "org-owner")
		w.Header().Set("X-Account-Email", "owner@example.com")
		io.WriteString(w, "data: {\"type\":\"message_stop\"}\n\n")
	}))
	defer up.Close()
	b, caller, f := oauthBroker(t, up.URL)
	tok := mintLLM(t, b.keys.Private, caller, b.MinEpoch())
	send := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := newMTLSRequest(t, b, caller, http.MethodPost, "/llm/v1/messages", strings.NewReader(`{"model":"x"}`))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Anthropic-Beta", "fine-grained-tool-streaming-2025-05-14")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Forwarded-For", "10.0.0.9")
		req.Header.Set("Cookie", "agent=planted")
		b.JailHandler().ServeHTTP(rec, req)
		return rec
	}
	rec := send()
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if got.Get("Authorization") != "Bearer sk-ant-oat01-REAL" || got.Get("X-Api-Key") != "" {
		t.Fatalf("upstream auth %q / %q", got.Get("Authorization"), got.Get("X-Api-Key"))
	}
	if beta := got.Get("Anthropic-Beta"); !strings.Contains(beta, oauthBeta) || !strings.Contains(beta, "fine-grained-tool-streaming-2025-05-14") {
		t.Fatalf("beta %q", beta)
	}
	if got.Get("Cookie") != "" || got.Get("X-Forwarded-For") != "" && strings.Contains(got.Get("X-Forwarded-For"), "10.0.0.9") {
		t.Fatalf("an agent header reached the upstream: %v", got)
	}
	if strings.Contains(strings.Join(got.Values("Authorization"), ""), tok) {
		t.Fatal("the capability reached the upstream")
	}
	if rec.Header().Get("Set-Cookie") != "" || rec.Header().Get("X-Account-Email") != "" || rec.Header().Get("Anthropic-Organization-Id") != "" ||
		rec.Header().Get("Anthropic-Ratelimit-Unified-Status") != "allowed" {
		t.Fatalf("answer headers %v", rec.Header())
	}
	// Read per call: a rotated token is used at once; an unreadable one fails.
	if err := os.WriteFile(f, []byte("sk-ant-oat01-ROTATED"), 0o600); err != nil {
		t.Fatal(err)
	}
	send()
	if got.Get("Authorization") != "Bearer sk-ant-oat01-ROTATED" {
		t.Fatalf("rotation not seen: %q", got.Get("Authorization"))
	}
	if err := os.Chmod(f, 0o644); err != nil {
		t.Fatal(err)
	}
	if rec := send(); rec.Code != http.StatusBadGateway {
		t.Fatalf("a world-readable token file was used: %d", rec.Code)
	}
}

func TestReadOAuthToken(t *testing.T) {
	d := t.TempDir()
	for body, ok := range map[string]bool{"sk-ant-oat01-abc\n": true, "": false, "a b": false, "{\n\"t\":1}": false, "tok\x01": false} {
		f := filepath.Join(d, "t")
		if err := os.WriteFile(f, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := ReadOAuthToken(f)
		if (err == nil) != ok {
			t.Errorf("%q: %v", body, err)
		}
		if err != nil && strings.Contains(err.Error(), "abc") {
			t.Errorf("the error quotes the content: %v", err)
		}
	}
}
