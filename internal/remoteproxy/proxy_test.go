package remoteproxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type auditSink struct {
	mu    sync.Mutex
	lines []AuditLine
}

func (s *auditSink) add(l AuditLine) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lines = append(s.lines, l)
}

func (s *auditSink) all() []AuditLine {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]AuditLine(nil), s.lines...)
}

// newTestHandler is NewHandler with Operators filled as lever.yaml would
// fill it, when a test leaves it nil: every login of AllowedUsers that is
// not a contact. TestTierFailsClosed calls NewHandler itself.
func newTestHandler(cfg Config) http.Handler {
	if cfg.Operators == nil {
		for _, l := range cfg.AllowedUsers {
			if _, ok := cfg.Contacts[l]; !ok {
				cfg.Operators = append(cfg.Operators, l)
			}
		}
	}
	return NewHandler(cfg)
}

// gateConfig is the least config that serves the chat page to chatOp.
func gateConfig(serveHost string) Config {
	return Config{ServeHost: serveHost, AllowedUsers: []string{chatOp}, ChatAgent: "boss"}
}

// gateProbe returns the status of one GET of the chat page by chatOp; a
// repeated key in hdr sends every value.
func gateProbe(t *testing.T, serveHost string, hdr http.Header) int {
	t.Helper()
	h := newTestHandler(gateConfig(serveHost))
	req := proxyRequest("GET", chatPagePath, nil)
	req.Header.Set("Tailscale-User-Login", chatOp)
	for k, vs := range hdr {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	rw := httptest.NewRecorder()
	h.ServeHTTP(rw, req)
	return rw.Code
}

func assertGateRefuses(t *testing.T, serveHost string, hdr http.Header) {
	t.Helper()
	if status := gateProbe(t, serveHost, hdr); status != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", status)
	}
}

func assertGateAdmits(t *testing.T, serveHost string, hdr http.Header) {
	t.Helper()
	if status := gateProbe(t, serveHost, hdr); status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
}

func TestCrossOriginRejected(t *testing.T) {
	assertGateRefuses(t, "mac.ts.net", http.Header{"Origin": {"https://evil.example"}})
}

func TestSameOriginAllowed(t *testing.T) {
	assertGateAdmits(t, "mac.ts.net", http.Header{"Origin": {"https://mac.ts.net"}})
}

// TestHTTPOriginRejected: the public origin is https, so http is another
// origin.
func TestHTTPOriginRejected(t *testing.T) {
	assertGateRefuses(t, "mac.ts.net", http.Header{"Origin": {"http://mac.ts.net"}})
}

func TestPageRequestAllowed(t *testing.T) {
	assertGateAdmits(t, "mac.ts.net", http.Header{"Origin": {"https://mac.ts.net"}, "Sec-Fetch-Site": {"same-origin"}})
}

func TestSecFetchCrossSiteRejected(t *testing.T) {
	assertGateRefuses(t, "mac.ts.net", http.Header{"Sec-Fetch-Site": {"cross-site"}})
}

func TestHeaderFreeCurlAllowed(t *testing.T) {
	assertGateAdmits(t, "mac.ts.net", nil) // no Origin, no Sec-Fetch-Site
}

// TestAllowedUsersPinning: the identity header must name a login of the
// list, and an empty list refuses everyone. There is no unnamed operator.
func TestAllowedUsersPinning(t *testing.T) {
	cases := []struct {
		name       string
		allowed    []string
		loginHdr   string
		wantStatus int
	}{
		{"empty list, no header", nil, "", http.StatusForbidden},
		{"empty list, header present", nil, "someone@example.com", http.StatusForbidden},
		{"non-empty list, login in list", []string{"a@example.com", "b@example.com"}, "b@example.com", 200},
		{"non-empty list, login missing", []string{"a@example.com"}, "", http.StatusForbidden},
		{"non-empty list, login not in list", []string{"a@example.com"}, "z@example.com", http.StatusForbidden},
		{"non-empty list, another case", []string{"a@example.com"}, "A@example.com", http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sink := &auditSink{}
			h := newTestHandler(Config{ServeHost: "mac.ts.net", AllowedUsers: tc.allowed, ChatAgent: "boss", Audit: sink.add})
			req := proxyRequest("GET", chatPagePath, nil)
			if tc.loginHdr != "" {
				req.Header.Set("Tailscale-User-Login", tc.loginHdr)
			}
			rw := httptest.NewRecorder()
			h.ServeHTTP(rw, req)
			if rw.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d", rw.Code, tc.wantStatus)
			}
			if tc.wantStatus != 200 {
				if l := sink.all(); len(l) != 1 || l[0].Decision != DecisionDenyUser {
					t.Fatalf("audit = %+v, want one deny-user line", l)
				}
			}
		})
	}
}

func TestOriginNullWithEmptyServeHostDenied(t *testing.T) {
	assertGateRefuses(t, "", http.Header{"Origin": {"null"}})
}

func TestEmptyServeHostDeniesAnyOriginBearingRequest(t *testing.T) {
	origins := []string{"null", "foo", "/evil", "https://evil.example", "https://mac.ts.net"}
	for _, o := range origins {
		t.Run(o, func(t *testing.T) {
			assertGateRefuses(t, "", http.Header{"Origin": {o}})
		})
	}
}

func TestEmptyServeHostDeniesHeaderFreeRequestToo(t *testing.T) {
	assertGateRefuses(t, "", nil) // no Origin, no Sec-Fetch-Site
}

func TestSubdomainOriginRejected(t *testing.T) {
	assertGateRefuses(t, "mac.ts.net", http.Header{"Origin": {"https://evil.mac.ts.net"}})
}

func TestSuffixOriginRejected(t *testing.T) {
	assertGateRefuses(t, "mac.ts.net", http.Header{"Origin": {"https://mac.ts.net.evil.example"}})
}

func TestServeHostCaseInsensitiveMatch(t *testing.T) {
	assertGateAdmits(t, "mac.ts.net", http.Header{"Origin": {"https://MAC.TS.NET"}})
}

// TestMultipleOriginHeadersRejected: Header.Get reads only the first value,
// so a downstream reader could see a smuggled second one.
func TestMultipleOriginHeadersRejected(t *testing.T) {
	assertGateRefuses(t, "mac.ts.net", http.Header{"Origin": {"https://mac.ts.net", "https://evil.example"}})
}

func TestMultipleSecFetchSiteHeadersRejected(t *testing.T) {
	assertGateRefuses(t, "mac.ts.net", http.Header{"Sec-Fetch-Site": {"same-origin", "cross-site"}})
}

// TestSecFetchSiteAllowlist: same-site is a sibling tailnet name, and
// unknown values fail closed.
func TestSecFetchSiteAllowlist(t *testing.T) {
	for value, want := range map[string]int{
		"same-origin":        200,
		"same-site":          http.StatusForbidden,
		"none":               200,
		"cross-site":         http.StatusForbidden,
		"unrecognized-value": http.StatusForbidden,
	} {
		if got := gateProbe(t, "mac.ts.net", http.Header{"Sec-Fetch-Site": {value}}); got != want {
			t.Errorf("Sec-Fetch-Site %q: status = %d, want %d", value, got, want)
		}
	}
}

const testServeHost = "mac.ts.net"

// proxyRequest sets Host to testServeHost: httptest's "example.com" is
// refused.
func proxyRequest(method, target string, body io.Reader) *http.Request {
	r := httptest.NewRequest(method, target, body)
	r.Host = testServeHost
	return r
}

// TestHostGateRefusesDNSRebinding: with no Origin or Sec-Fetch-Site, only
// the Host check stops a rebound page; its Host is always the attacker's
// name.
func TestHostGateRefusesDNSRebinding(t *testing.T) {
	h := newTestHandler(Config{ServeHost: testServeHost, ListenPort: 8445, AllowedUsers: []string{"victim@example.com"}, ChatAgent: "boss"})
	for _, tc := range []struct {
		name, host string
		want       int
	}{
		{"the tailnet name", testServeHost, 200},
		{"loopback probe on the proxy's own port", "127.0.0.1:8445", 200},
		{"ipv6 loopback probe", "[::1]:8445", 200},
		{"localhost probe", "localhost:8445", 200},
		{"a rebound attacker domain", "evil.example", 403},
		{"a rebound attacker domain on our port", "evil.example:8445", 403},
		{"loopback on a DIFFERENT port", "127.0.0.1:9999", 403},
		{"the tailnet name as a suffix", "evil-mac.ts.net", 403},
		{"the tailnet name as a prefix", "mac.ts.net.evil.test", 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", chatPagePath, nil)
			req.Host = tc.host
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.Header.Set("Tailscale-User-Login", "victim@example.com")
			rw := httptest.NewRecorder()
			h.ServeHTTP(rw, req)
			if rw.Code != tc.want {
				t.Fatalf("Host %q → %d, want %d", tc.host, rw.Code, tc.want)
			}
		})
	}
}

// TestAuditFieldsAreBoundedOnEveryDecisionPath: denials are audited before
// any identity check, so caller text must be capped.
func TestAuditFieldsAreBoundedOnEveryDecisionPath(t *testing.T) {
	huge := strings.Repeat("A", 4096)
	for _, tc := range []struct {
		name     string
		host     string
		allowed  []string
		decision Decision
	}{
		{"denied before any identity check", "evil.example", nil, DecisionDenyHost},
		{"denied by the allowlist", testServeHost, []string{"a@example.com"}, DecisionDenyUser},
		{"denied by the empty allowlist", testServeHost, nil, DecisionDenyUser},
		{"admitted, then no route", testServeHost, []string{huge + "@example.com"}, DecisionNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink := &auditSink{}
			h := newTestHandler(Config{ServeHost: testServeHost, ListenPort: 8445, AllowedUsers: tc.allowed, ChatAgent: "boss", Audit: sink.add})
			req := httptest.NewRequest(huge, "/"+huge, nil)
			req.Host = tc.host
			req.Header.Set("Tailscale-User-Login", huge+"@example.com")
			h.ServeHTTP(httptest.NewRecorder(), req)

			lines := sink.all()
			if len(lines) != 1 {
				t.Fatalf("%d audit lines, want exactly 1", len(lines))
			}
			l := lines[0]
			if l.Decision != tc.decision {
				t.Fatalf("decision = %q, want %q", l.Decision, tc.decision)
			}
			for _, f := range []struct{ name, value string }{
				{"path", l.Path}, {"method", l.Method}, {"ts_login", l.TSLogin},
			} {
				if len(f.value) > maxAuditFieldLen+len("…") {
					t.Errorf("audited %s is %d bytes, want at most %d", f.name, len(f.value), maxAuditFieldLen+len("…"))
				}
				if strings.Contains(f.value, huge) {
					t.Errorf("audited %s carries the caller's text whole", f.name)
				}
			}
		})
	}
}

// TestTheGateDecidesOnTheWholeLoginNotTheAuditCopy: deciding on the
// truncated copy would merge logins sharing a prefix.
func TestTheGateDecidesOnTheWholeLoginNotTheAuditCopy(t *testing.T) {
	prefix := strings.Repeat("a", maxAuditFieldLen)
	allowed := prefix + "-real@example.com"
	twin := prefix + "-impostor@example.com"

	sink := &auditSink{}
	h := newTestHandler(Config{ServeHost: testServeHost, AllowedUsers: []string{allowed}, ChatAgent: "boss", Audit: sink.add})

	req := proxyRequest("GET", chatPagePath, nil)
	req.Header.Set("Tailscale-User-Login", allowed)
	rw := httptest.NewRecorder()
	h.ServeHTTP(rw, req)
	if rw.Code != 200 {
		t.Fatalf("the operator on the allowlist was refused: %d", rw.Code)
	}

	req = proxyRequest("GET", chatPagePath, nil)
	req.Header.Set("Tailscale-User-Login", twin)
	rw = httptest.NewRecorder()
	h.ServeHTTP(rw, req)
	if rw.Code != http.StatusForbidden {
		t.Fatalf("a login sharing the allowed one's first %d bytes was admitted: %d", maxAuditFieldLen, rw.Code)
	}
	for _, l := range sink.all() {
		if len(l.TSLogin) > maxAuditFieldLen+len("…") {
			t.Fatalf("audited ts_login is %d bytes, want at most %d", len(l.TSLogin), maxAuditFieldLen+len("…"))
		}
	}
}

// navRequest is a cross-site top-level page load with no Origin. In hdr, an
// empty value deletes a header and a repeated key sends every value.
func navRequest(method, target, login string, hdr ...string) *http.Request {
	req := proxyRequest(method, target, nil)
	if login != "" {
		req.Header.Set("Tailscale-User-Login", login)
	}
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	req.Header.Set("Sec-Fetch-Dest", "document")
	set := map[string]bool{}
	for i := 0; i+1 < len(hdr); i += 2 {
		k, v := http.CanonicalHeaderKey(hdr[i]), hdr[i+1]
		if !set[k] {
			req.Header.Del(k)
			set[k] = true
		}
		if v != "" {
			req.Header.Add(k, v)
		}
	}
	return req
}

// TestEntryNavigation: only a top-level GET/HEAD navigation to an entry page
// with no Origin passes cross-site; another path, method, frame, fetch,
// WebSocket, missing or repeated Fetch Metadata, or an Origin is refused.
func TestEntryNavigation(t *testing.T) {
	cases := []struct {
		name, method, path string
		hdr                []string
		want               int
		reason             string
	}{
		{"cross-site GET /", "GET", "/", nil, http.StatusFound, ReasonCrossSiteNavigation},
		{"cross-site GET chat page", "GET", chatPagePath, nil, http.StatusOK, ReasonCrossSiteNavigation},
		{"same-site GET /", "GET", "/", []string{"Sec-Fetch-Site", "same-site"}, http.StatusFound, ReasonSameSiteNavigation},
		{"cross-site HEAD /", "HEAD", "/", nil, http.StatusFound, ReasonCrossSiteNavigation},
		{"cross-site HEAD chat page", "HEAD", chatPagePath, nil, http.StatusOK, ReasonCrossSiteNavigation},
		{"query on /", "GET", "/?from=mail", nil, http.StatusFound, ReasonCrossSiteNavigation},
		{"user activation", "GET", "/", []string{"Sec-Fetch-User", "?1"}, http.StatusFound, ReasonCrossSiteNavigation},
		{"upper-case values", "GET", "/", []string{"Sec-Fetch-Mode", "Navigate", "Sec-Fetch-Dest", "Document"}, http.StatusFound, ReasonCrossSiteNavigation},
		{"same-origin keeps no reason", "GET", "/", []string{"Sec-Fetch-Site", "same-origin"}, http.StatusFound, ""},
		{"cross-site GET terminal document", "GET", "/lever/terminal/w1", nil, http.StatusOK, ReasonCrossSiteNavigation},

		// The hub page's links to an instance (W14a): the stable links are
		// entry pages; the API paths under them are not.
		{"cross-site GET stable chat link", "GET", "/lever/go/w1/chat", nil, http.StatusSeeOther, ReasonCrossSiteNavigation},
		// Admitted: this config has no web terminal, so the page says so.
		{"cross-site GET stable terminal link", "GET", "/lever/go/w1/terminal", nil, http.StatusConflict, ReasonCrossSiteNavigation},
		{"agent info API", "GET", "/lever/api/agents/w1/info", nil, http.StatusForbidden, ""},

		{"terminal script", "GET", "/lever/terminal.js", nil, http.StatusForbidden, ""},
		{"terminal ticket", "POST", "/lever/api/agents/w1/terminal", nil, http.StatusForbidden, ""},
		{"terminal socket", "GET", "/lever/api/agents/w1/terminal/ws", nil, http.StatusForbidden, ""},
		{"terminal document, bad name", "GET", "/lever/terminal/W1", nil, http.StatusForbidden, ""},
		{"terminal document, deeper", "GET", "/lever/terminal/w1/x", nil, http.StatusForbidden, ""},
		{"terminal prefix", "GET", "/lever/terminal/", nil, http.StatusForbidden, ""},

		{"lever API", "GET", chatAgentsPath, nil, http.StatusForbidden, ""},
		{"push key", "GET", "/lever/api/push/key", nil, http.StatusForbidden, ""},
		{"chat script", "GET", "/lever/chat.js", nil, http.StatusForbidden, ""},
		{"manifest", "GET", chatManifestPath, nil, http.StatusForbidden, ""},
		{"lever prefix", "GET", "/lever", nil, http.StatusForbidden, ""},
		{"chat page with a slash", "GET", chatPagePath + "/", nil, http.StatusForbidden, ""},
		{"hub API", "GET", "/api/v1/agents", nil, http.StatusForbidden, ""},
		{"hub page", "GET", "/agents", nil, http.StatusForbidden, ""},
		{"hub chat page", "GET", "/chat/dm/x", nil, http.StatusForbidden, ""},
		{"sign-in route", "GET", "/auth/login", nil, http.StatusForbidden, ""},
		{"POST navigation", "POST", "/", nil, http.StatusForbidden, ""},
		{"PUT", "PUT", "/", nil, http.StatusForbidden, ""},
		{"DELETE", "DELETE", chatPagePath, nil, http.StatusForbidden, ""},
		{"iframe", "GET", "/", []string{"Sec-Fetch-Dest", "iframe"}, http.StatusForbidden, ""},
		{"frame", "GET", "/", []string{"Sec-Fetch-Dest", "frame"}, http.StatusForbidden, ""},
		{"embed", "GET", "/", []string{"Sec-Fetch-Dest", "embed", "Sec-Fetch-Mode", "no-cors"}, http.StatusForbidden, ""},
		{"object", "GET", "/", []string{"Sec-Fetch-Dest", "object"}, http.StatusForbidden, ""},
		{"fetch", "GET", "/", []string{"Sec-Fetch-Mode", "cors", "Sec-Fetch-Dest", "empty"}, http.StatusForbidden, ""},
		{"subresource", "GET", chatPagePath, []string{"Sec-Fetch-Mode", "no-cors", "Sec-Fetch-Dest", "script"}, http.StatusForbidden, ""},
		{"WebSocket", "GET", "/", []string{"Sec-Fetch-Mode", "websocket", "Sec-Fetch-Dest", "empty", "Upgrade", "websocket", "Connection", "Upgrade"}, http.StatusForbidden, ""},
		{"no Sec-Fetch-Mode", "GET", "/", []string{"Sec-Fetch-Mode", ""}, http.StatusForbidden, ""},
		{"no Sec-Fetch-Dest", "GET", "/", []string{"Sec-Fetch-Dest", ""}, http.StatusForbidden, ""},
		{"two Sec-Fetch-Mode", "GET", "/", []string{"Sec-Fetch-Mode", "navigate", "Sec-Fetch-Mode", "navigate"}, http.StatusForbidden, ""},
		{"two Sec-Fetch-Dest", "GET", "/", []string{"Sec-Fetch-Dest", "document", "Sec-Fetch-Dest", "iframe"}, http.StatusForbidden, ""},
		{"two Sec-Fetch-Site", "GET", "/", []string{"Sec-Fetch-Site", "cross-site", "Sec-Fetch-Site", "cross-site"}, http.StatusForbidden, ""},
		{"unknown Sec-Fetch-Site", "GET", "/", []string{"Sec-Fetch-Site", "cross-origin"}, http.StatusForbidden, ""},
		{"Origin of another site", "GET", "/", []string{"Origin", "https://evil.test"}, http.StatusForbidden, ""},
		{"Origin null", "GET", "/", []string{"Origin", "null"}, http.StatusForbidden, ""},
		{"own Origin on a cross-site load", "GET", "/", []string{"Origin", "https://" + testServeHost}, http.StatusForbidden, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var lines []AuditLine
			cfg := chatConfig(t, nil)
			cfg.Audit = func(l AuditLine) { lines = append(lines, l) }
			rw := httptest.NewRecorder()
			newTestHandler(cfg).ServeHTTP(rw, navRequest(tc.method, tc.path, chatOp, tc.hdr...))
			if rw.Code != tc.want {
				t.Fatalf("status %d, want %d (%s)", rw.Code, tc.want, rw.Body)
			}
			if len(lines) != 1 {
				t.Fatalf("audit lines = %d, want 1", len(lines))
			}
			if lines[0].Reason != tc.reason {
				t.Errorf("audit reason = %q, want %q", lines[0].Reason, tc.reason)
			}
			if tc.want == http.StatusForbidden {
				if lines[0].Decision != DecisionDenyOrigin {
					t.Errorf("decision = %q, want %q", lines[0].Decision, DecisionDenyOrigin)
				}
				return
			}
			if lines[0].Decision != DecisionAllow {
				t.Errorf("decision = %q, want allow", lines[0].Decision)
			}
			if !strings.Contains(rw.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") || rw.Header().Get("X-Frame-Options") != "DENY" {
				t.Errorf("an entry page may be framed: %v", rw.Header())
			}
		})
	}
}

// TestNoManagerNoPage: with no manager configured, "/" still redirects, and
// every /lever/ route answers 503; nothing is forwarded anywhere.
func TestNoManagerNoPage(t *testing.T) {
	cfg := chatConfig(t, nil)
	cfg.ChatAgent = ""
	h := newTestHandler(cfg)
	if rw := chatDo(h, chatOp, "GET", "/"); rw.Code != http.StatusFound || rw.Header().Get("Location") != chatPagePath {
		t.Fatalf("GET /: %d %q, want 302 to the chat page", rw.Code, rw.Header().Get("Location"))
	}
	for _, p := range []string{chatPagePath, chatAgentsPath, "/lever/api/rooms"} {
		if rw := chatDo(h, chatOp, "GET", p); rw.Code != http.StatusServiceUnavailable {
			t.Errorf("GET %s: %d, want 503", p, rw.Code)
		}
	}
	if rw := chatDo(h, chatOp, "GET", "/agents"); rw.Code != http.StatusNotFound {
		t.Errorf("GET /agents: %d, want 404", rw.Code)
	}
}

func TestRefusedNavigationIsAPage(t *testing.T) {
	var lines []AuditLine
	cfg := chatConfig(t, nil)
	cfg.Audit = func(l AuditLine) { lines = append(lines, l) }
	h := newTestHandler(cfg)

	rw := httptest.NewRecorder()
	h.ServeHTTP(rw, navRequest("GET", "/agents", chatOp))
	if rw.Code != http.StatusForbidden {
		t.Fatalf("status %d, want 403", rw.Code)
	}
	for k, want := range map[string]string{
		"Content-Type":            "text/html; charset=utf-8",
		"Cache-Control":           "no-store",
		"X-Content-Type-Options":  "nosniff",
		"X-Frame-Options":         "DENY",
		"Content-Security-Policy": "default-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'",
	} {
		if got := rw.Header().Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	body := rw.Body.String()
	for _, want := range []string{"<p>cross-site request refused</p>", `<a href="/">Open the chat</a>`} {
		if !strings.Contains(body, want) {
			t.Errorf("body %q lacks %q", body, want)
		}
	}
	if strings.Contains(strings.ToLower(body), "<script") {
		t.Errorf("refusal page has a script: %q", body)
	}
	if len(lines) != 1 || lines[0].Decision != DecisionDenyOrigin || lines[0].Status != http.StatusForbidden {
		t.Errorf("audit = %+v, want one deny-origin 403", lines)
	}

	for _, req := range []*http.Request{navRequest("POST", "/", chatOp), navRequest("GET", "/", chatOp, "Origin", "https://evil.test")} {
		rw = httptest.NewRecorder()
		h.ServeHTTP(rw, req)
		if rw.Code != http.StatusForbidden || rw.Header().Get("Content-Type") != "text/html; charset=utf-8" {
			t.Errorf("%s %s Origin %q: %d %q, want a 403 page", req.Method, req.URL.Path, req.Header.Get("Origin"), rw.Code, rw.Header().Get("Content-Type"))
		}
	}

	rw = httptest.NewRecorder()
	h.ServeHTTP(rw, navRequest("HEAD", "/agents", chatOp))
	if rw.Code != http.StatusForbidden || rw.Header().Get("Content-Type") != "text/html; charset=utf-8" || rw.Body.Len() != 0 {
		t.Errorf("HEAD: %d %q %d bytes, want a bodiless 403 page", rw.Code, rw.Header().Get("Content-Type"), rw.Body.Len())
	}

	for name, hdr := range map[string][]string{
		"iframe":          {"Sec-Fetch-Dest", "iframe"},
		"fetch":           {"Sec-Fetch-Mode", "cors", "Sec-Fetch-Dest", "empty"},
		"no fetch mode":   {"Sec-Fetch-Mode", ""},
		"two fetch modes": {"Sec-Fetch-Mode", "navigate", "Sec-Fetch-Mode", "navigate"},
	} {
		rw = httptest.NewRecorder()
		h.ServeHTTP(rw, navRequest("GET", "/agents", chatOp, hdr...))
		if rw.Code != http.StatusForbidden || !strings.HasPrefix(rw.Header().Get("Content-Type"), "text/plain") {
			t.Errorf("%s: %d %q, want a text/plain 403", name, rw.Code, rw.Header().Get("Content-Type"))
		}
	}
}

func TestRefusalPageEscapes(t *testing.T) {
	got := refusalPage(`<b>"x"</b>`)
	if strings.Contains(got, "<b>") || !strings.Contains(got, "&lt;b&gt;&#34;x&#34;&lt;/b&gt;") {
		t.Errorf("refusalPage did not escape: %q", got)
	}
}

// TestRefusedNavigationCarriesNoReason: a navigation denied by a later
// check is audited without a navigation reason.
func TestRefusedNavigationCarriesNoReason(t *testing.T) {
	var lines []AuditLine
	cfg := chatConfig(t, nil)
	cfg.Audit = func(l AuditLine) { lines = append(lines, l) }
	rw := httptest.NewRecorder()
	newTestHandler(cfg).ServeHTTP(rw, navRequest("GET", "/", "stranger@x"))
	if rw.Code != http.StatusForbidden {
		t.Fatalf("status %d, want 403", rw.Code)
	}
	if len(lines) != 1 || lines[0].Decision != DecisionDenyUser || lines[0].Reason != "" {
		t.Fatalf("audit = %+v, want one deny-user line with no reason", lines)
	}
}
