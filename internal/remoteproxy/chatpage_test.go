package remoteproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/png"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"testing"
)

const (
	chatOp    = "op@x"
	chatUID   = "u-op"
	chatMgrID = "id-mgr"
)

// pageHub names the operator at /api/v1/auth/me and answers everything else
// 200 {}.
type pageHub struct {
	*httptest.Server
	mu   sync.Mutex
	seen []string
	me   func(w http.ResponseWriter, r *http.Request)
	// route, when set, answers a request it reports true for.
	route func(w http.ResponseWriter, r *http.Request) bool
}

func newPageHub(t *testing.T) *pageHub {
	h := &pageHub{}
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/auth/me" {
			h.mu.Lock()
			me := h.me
			h.mu.Unlock()
			if me != nil {
				me(w, r)
				return
			}
			_, _ = io.WriteString(w, `{"id":"`+chatUID+`"}`)
			return
		}
		h.mu.Lock()
		h.seen = append(h.seen, r.Method+" "+r.URL.RequestURI())
		route := h.route
		h.mu.Unlock()
		if route != nil && route(w, r) {
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(h.Close)
	return h
}

func (h *pageHub) reached() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.seen...)
}

// chatConfig is the chat page's config for an operator (chatOp) and a
// contact (c@x). hub is unused: nothing is forwarded.
func chatConfig(t *testing.T, hub *pageHub) Config {
	t.Helper()
	return Config{ServeHost: testServeHost,
		AllowedUsers: []string{chatOp, "c@x"}, Contacts: map[string][]string{"c@x": {"w1"}},
		ContactSession: func(string) error { return nil },
		ChatAgent:      "boss",
		Workers:        []string{"w1", "w2", "w3"},
		ContactSee:     map[string][]string{"c@x": {"w2"}},
		AgentRecords: func(context.Context) (map[string]AgentRecord, error) {
			return map[string]AgentRecord{"boss": {Phase: "running"}, "w1": {Phase: "running"},
				"w2": {Phase: "running"}, "w3": {Phase: "suspended"}}, nil
		}}
}

func chatDo(h http.Handler, login, method, target string, hdr ...string) *httptest.ResponseRecorder {
	req := proxyRequest(method, target, nil)
	if login != "" {
		req.Header.Set("Tailscale-User-Login", login)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rw := httptest.NewRecorder()
	h.ServeHTTP(rw, req)
	return rw
}

func TestChatPageServesItsFiles(t *testing.T) {
	hub := newPageHub(t)
	h := newTestHandler(chatConfig(t, hub))
	for path, ctype := range map[string]string{
		"/lever/chat":                  "text/html; charset=utf-8",
		"/lever/chat.css":              "text/css; charset=utf-8",
		"/lever/base.js":               "text/javascript; charset=utf-8",
		"/lever/chat.js":               "text/javascript; charset=utf-8",
		"/lever/chatcore.js":           "text/javascript; charset=utf-8",
		"/lever/agentpanel.js":         "text/javascript; charset=utf-8",
		"/lever/roomadmin.js":          "text/javascript; charset=utf-8",
		chatManifestPath:               "application/manifest+json",
		"/lever/icon-192.png":          "image/png",
		"/lever/icon-512.png":          "image/png",
		"/lever/icon-maskable-512.png": "image/png",
		"/lever/apple-touch-icon.png":  "image/png",
	} {
		rw := chatDo(h, chatOp, "GET", path)
		if rw.Code != http.StatusOK || rw.Header().Get("Content-Type") != ctype || rw.Body.Len() == 0 {
			t.Errorf("%s: %d %q (%d bytes), want 200 %s", path, rw.Code, rw.Header().Get("Content-Type"), rw.Body.Len(), ctype)
		}
		if got := rw.Header().Get("Content-Security-Policy"); got != chatCSPFor(testServeHost, "", false) {
			t.Errorf("%s: CSP %q", path, got)
		}
		for k, want := range map[string]string{"X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY",
			"Referrer-Policy": "no-referrer", "Cache-Control": "private, no-cache"} {
			if got := rw.Header().Get(k); got != want {
				t.Errorf("%s: %s = %q, want %q", path, k, got, want)
			}
		}
		etag := rw.Header().Get("ETag")
		if etag == "" {
			t.Errorf("%s: no ETag", path)
		}
		// A front that compresses weakens the tag; a client may send a list.
		for _, inm := range []string{etag, "W/" + etag, `"other", ` + etag, `"other",W/` + etag, "*"} {
			again := chatDo(h, chatOp, "GET", path, "If-None-Match", inm)
			if again.Code != http.StatusNotModified || again.Body.Len() != 0 {
				t.Errorf("%s: If-None-Match %s answered %d with %d bytes, want 304 and none", path, inm, again.Code, again.Body.Len())
			}
			if h := again.Header(); h.Get("ETag") != etag || h.Get("Cache-Control") != "private, no-cache" || h.Get("Content-Type") != ctype {
				t.Errorf("%s: the 304 lacks the file's headers: %v", path, h)
			}
		}
		for _, inm := range []string{`"other"`, "", ",", strings.Trim(etag, `"`), `W/"other"`, `"x` + etag[1:], etag + `x`, `x` + etag, `"*"`, "W/*"} {
			if again := chatDo(h, chatOp, "GET", path, "If-None-Match", inm); again.Code != http.StatusOK {
				t.Errorf("%s: If-None-Match %q answered %d, want 200", path, inm, again.Code)
			}
		}
		if head := chatDo(h, chatOp, "HEAD", path); head.Code != http.StatusOK || head.Body.Len() != 0 {
			t.Errorf("%s: HEAD answered %d with %d bytes", path, head.Code, head.Body.Len())
		}
	}
	if got := hub.reached(); len(got) != 0 {
		t.Fatalf("the hub was asked for lever's own files: %v", got)
	}
}

// Script and style come from /lever/ only: on this origin 'self' would also
// admit an agent-written .js the hub serves under /api/.
func TestChatPageCSPAllowsNoInlineCode(t *testing.T) {
	csp := chatCSPFor("mac.ts.net", "", false)
	for _, bad := range []string{"unsafe-inline", "unsafe-eval", "*", "data:", "blob:", "http:", "https:", "script-src 'self'", "style-src 'self'"} {
		if strings.Contains(csp, bad) {
			t.Errorf("chat CSP contains %q: %s", bad, csp)
		}
	}
	for _, need := range []string{"default-src 'none'", "script-src mac.ts.net/lever/agentpanel.js mac.ts.net/lever/attach.js mac.ts.net/lever/base.js mac.ts.net/lever/chat.js mac.ts.net/lever/chatcore.js mac.ts.net/lever/farview.js mac.ts.net/lever/fileview.js mac.ts.net/lever/roomadmin.js mac.ts.net/lever/sidecol.js;", "style-src mac.ts.net/lever/;",
		"img-src mac.ts.net/lever/;", "manifest-src mac.ts.net/lever/;", "connect-src 'self'", "base-uri 'none'", "form-action 'none'", "frame-ancestors 'none'",
		"require-trusted-types-for 'script'", "trusted-types 'none'"} {
		if !strings.Contains(csp, need) {
			t.Errorf("chat CSP lacks %q: %s", need, csp)
		}
	}
	if strings.Contains(csp, "worker-src") {
		t.Errorf("push off: the CSP names a worker source: %s", csp)
	}
	if want := "default-src 'none'; script-src mac.ts.net/lever/agentpanel.js mac.ts.net/lever/attach.js mac.ts.net/lever/base.js mac.ts.net/lever/chat.js mac.ts.net/lever/chatcore.js mac.ts.net/lever/farview.js mac.ts.net/lever/fileview.js mac.ts.net/lever/roomadmin.js mac.ts.net/lever/sidecol.js; style-src mac.ts.net/lever/; connect-src 'self'; " +
		"img-src mac.ts.net/lever/; manifest-src mac.ts.net/lever/; base-uri 'none'; form-action 'none'; " +
		"frame-ancestors 'none'; require-trusted-types-for 'script'; trusted-types 'none'"; csp != want {
		t.Errorf("chat CSP\n got %s\nwant %s", csp, want)
	}
	if got := chatCSPFor("127.0.0.1:8445", "", false); !strings.Contains(got, "script-src 127.0.0.1:8445/lever/agentpanel.js 127.0.0.1:8445/lever/attach.js 127.0.0.1:8445/lever/base.js 127.0.0.1:8445/lever/chat.js ") {
		t.Errorf("an address with a port must be nameable: %s", got)
	}
	// An IPv6 literal cannot be written into CSP, and an unparsable source
	// would leave the page with no script.
	for _, odd := range []string{"", "a b", "a;script-src *", "a,b", "a'b", "a/b", "*", "*.ts.net", "[::1]:8445", "[fd7a::1]", "fd7a::1",
		"https:", "data:", "a:", ":80", "a:b", "a:80:90", strings.Repeat("a", 256)} {
		got := chatCSPFor(odd, "", false)
		if !strings.Contains(got, "script-src 'self';") || !strings.Contains(got, "img-src 'self'; manifest-src 'self';") ||
			(odd != "" && strings.Contains(got, odd)) {
			t.Errorf("chatCSPFor(%q) = %s, want the 'self' fallback", odd, got)
		}
	}
}

func TestChatPageRootRedirect(t *testing.T) {
	hub := newPageHub(t)
	h := newTestHandler(chatConfig(t, hub))
	for _, target := range []string{"/", "/?returnTo=//evil.test", "/?x=https://evil.test/lever/chat"} {
		for _, method := range []string{"GET", "HEAD"} {
			rw := chatDo(h, chatOp, method, target)
			if rw.Code != http.StatusFound || rw.Header().Get("Location") != chatPagePath {
				t.Errorf("%s %s: %d Location %q, want 302 %s", method, target, rw.Code, rw.Header().Get("Location"), chatPagePath)
			}
			if got := rw.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("%s %s: Cache-Control %q, want no-store", method, target, got)
			}
		}
	}
	if got := hub.reached(); len(got) != 0 {
		t.Fatalf("the root redirect reached the hub: %v", got)
	}
	if rw := chatDo(h, chatOp, "POST", "/", "Origin", "https://"+testServeHost); rw.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /: %d, want 405", rw.Code)
	}
	for _, p := range []string{"/agents", "/chat", "/leverage", "/api/v1/agents"} {
		if rw := chatDo(h, chatOp, "GET", p); rw.Code != http.StatusNotFound || rw.Header().Get("Location") != "" {
			t.Errorf("GET %s: %d, want 404", p, rw.Code)
		}
	}
}

func TestChatPageOwnsItsPrefix(t *testing.T) {
	hub := newPageHub(t)
	h := newTestHandler(chatConfig(t, hub))
	for _, p := range []string{"/lever", "/lever/", "/lever/nope", "/lever/chat/", "/lever/chat.html", "/lever/chatui/chat.js",
		"/lever/api/", "/lever/api/chat", "/lever/api/chat/x", "/lever/api/agents/", "/lever/api/agents/w1", "/lever/api/agentsx", "/lever/chatcore.test.mjs", "/lever/chat.test.mjs", "/lever/chatcss.test.mjs",
		"/lever/fakebrowser.mjs", "/lever/chatfixture.mjs", "/lever/package.json"} {
		rw := chatDo(h, chatOp, "GET", p)
		if rw.Code != http.StatusNotFound || rw.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("GET %s: %d (Cache-Control %q), want an uncached 404", p, rw.Code, rw.Header().Get("Cache-Control"))
		}
		if rw.Header().Get("Content-Security-Policy") != chatCSPFor(testServeHost, "", false) || rw.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("GET %s: the 404 lacks the page's headers", p)
		}
		if head := chatDo(h, chatOp, "HEAD", p); head.Code != http.StatusNotFound || head.Body.Len() != 0 {
			t.Errorf("HEAD %s: %d with %d bytes, want a bodiless 404", p, head.Code, head.Body.Len())
		}
	}
	if rw := chatDo(h, chatOp, "GET", "/lever/../api/v1/agents"); rw.Code != http.StatusBadRequest {
		t.Errorf("GET /lever/../api/v1/agents: %d, want 400", rw.Code)
	}
	for _, m := range []string{"POST", "PUT", "DELETE", "PATCH", "OPTIONS"} {
		for _, p := range []string{chatPagePath, "/lever/chat.js", chatManifestPath, "/lever/icon-192.png"} {
			if rw := chatDo(h, chatOp, m, p); rw.Code != http.StatusMethodNotAllowed || rw.Header().Get("Allow") != "GET, HEAD" {
				t.Errorf("%s %s: %d Allow %q, want 405 and the allowed methods", m, p, rw.Code, rw.Header().Get("Allow"))
			}
		}
	}
	if got := hub.reached(); len(got) != 0 {
		t.Fatalf("a /lever/ request reached the hub: %v", got)
	}
}

func TestChatPageStaysBehindTheGate(t *testing.T) {
	hub := newPageHub(t)
	h := newTestHandler(chatConfig(t, hub))
	for name, hdr := range map[string][]string{
		"unknown login":      {"Tailscale-User-Login", "stranger@x"},
		"cross origin":       {"Origin", "https://evil.test"},
		"cross site":         {"Sec-Fetch-Site", "cross-site"},
		"same-site sibling":  {"Sec-Fetch-Site", "same-site"},
		"comma-joined login": {"Tailscale-User-Login", "evil@x, " + chatOp},
	} {
		for _, p := range []string{"/", chatPagePath, "/lever/chat.js", chatAgentsPath, chatManifestPath, "/lever/icon-512.png"} {
			login := chatOp
			if hdr[0] == "Tailscale-User-Login" {
				login = ""
			}
			if rw := chatDo(h, login, "GET", p, hdr...); rw.Code != http.StatusForbidden {
				t.Errorf("%s, GET %s: %d, want 403", name, p, rw.Code)
			}
		}
	}
	if rw := chatDo(h, "", "GET", chatAgentsPath); rw.Code != http.StatusForbidden {
		t.Errorf("no login: %d, want 403", rw.Code)
	}
	req := proxyRequest("GET", chatAgentsPath, nil)
	req.Host = "evil.test"
	req.Header.Set("Tailscale-User-Login", chatOp)
	rw := httptest.NewRecorder()
	h.ServeHTTP(rw, req)
	if rw.Code != http.StatusForbidden {
		t.Errorf("foreign Host: %d, want 403", rw.Code)
	}
}

func TestChatPageAuditsEveryAnswer(t *testing.T) {
	hub := newPageHub(t)
	cfg := chatConfig(t, hub)
	var mu sync.Mutex
	var lines []AuditLine
	cfg.Audit = func(l AuditLine) { mu.Lock(); lines = append(lines, l); mu.Unlock() }
	h := newTestHandler(cfg)
	for _, c := range []struct {
		method, path string
		status       int
	}{
		{"GET", "/", http.StatusFound},
		{"GET", chatPagePath, http.StatusOK},
		{"GET", "/lever/chat.js", http.StatusOK},
		{"GET", chatAgentsPath, http.StatusOK},
	} {
		lines = nil
		chatDo(h, chatOp, c.method, c.path)
		if len(lines) != 1 || lines[0].Decision != DecisionAllow || lines[0].Status != c.status || lines[0].Path != c.path || lines[0].TSLogin != chatOp {
			t.Errorf("%s %s: audit %+v, want one allow line with status %d", c.method, c.path, lines, c.status)
		}
	}
	for _, c := range []struct {
		method, path string
		status       int
		decision     Decision
	}{
		{"GET", "/lever/nope", http.StatusNotFound, DecisionNotFound},
		{"GET", "/agents", http.StatusNotFound, DecisionNotFound},
		{"POST", chatPagePath, http.StatusMethodNotAllowed, DecisionDenyWrite},
	} {
		lines = nil
		chatDo(h, chatOp, c.method, c.path)
		if len(lines) != 1 || lines[0].Decision != c.decision || lines[0].Status != c.status {
			t.Errorf("%s %s: audit %+v, want one %s line with status %d", c.method, c.path, lines, c.decision, c.status)
		}
	}
}

// chatSinkRE matches ways an edit could turn text into markup or code. open(
// is a page-level or window.open call; a method of another object
// (XMLHttpRequest.open) is not.
var chatSinkRE = regexp.MustCompile(`innerHTML|outerHTML|insertAdjacentHTML|document\.write|\beval\s*\(|new\s+Function|setTimeout\s*\(\s*['"\x60]|setInterval\s*\(\s*['"\x60]|srcdoc|javascript:|createContextualFragment|DOMParser|\.setHTML|parseHTMLUnsafe|import\s*\(|\.src\s*=|\.href\s*=|location\s*(\.href)?\s*=(?:[^=]|$)|location\.(assign|replace)|\blocation\s*\[|\bnavigat(e|ion)\b|Object\.assign\(\s*location|Reflect\.set\(\s*location|(?:^|[^.\w$])open\s*\(|\b(?:window|self|globalThis|top|parent|opener|frames)\s*\.\s*open\s*\(|\[\s*['"\x60]open['"\x60]\s*\]|setAttributeNS\(|createElementNS\(|setAttribute\(\s*['"\x60](on|style|src)|\[\s*['"\x60][^\]]*\+`)

func TestMarkupSinkRuleOpen(t *testing.T) {
	for src, bad := range map[string]bool{"open('x')": true, "window.open('x')": true, " open (u)": true, "window . open(u)": true, "self.open(u)": true, "globalThis . open(u)": true, "top.open(u)": true, "parent.open(u)": true,
		"opener.open(u)": true, "frames.open(u)": true, "window['open'](u)": true, "x[ \"open\" ](u)": true, "el.setAttributeNS(n, k, v)": true,
		"document.createElementNS(ns, 'svg')": true,
		"location = u":                        true, "location.href=u": true, "typeof location === 'undefined'": false,
		"location['href'] = u": true, "navigation.navigate(u)": true, "Object.assign(location, {href: u})": true,
		"Reflect.set(location, 'href', u)": true, "navigator.serviceWorker": false,
		"xhr.open('POST', p)": false, "$open(u)": false} {
		if got := chatSinkRE.MatchString(src); got != bad {
			t.Errorf("%q: matched %v, want %v", src, got, bad)
		}
	}
}

// The page shows agent text on the operator's origin, so its script may only
// ever write text.
func TestChatPageHasNoMarkupSink(t *testing.T) {
	for _, name := range []string{"chatui/base.js", "chatui/chat.js", "chatui/chatcore.js", "chatui/agentpanel.js", "chatui/roomadmin.js", "chatui/farview.js", "chatui/attach.js", "chatui/fileview.js", "chatui/file.js", "chatui/embedpanel.js", "chatui/embedunread.js", "chatui/sw.js"} {
		b, err := chatUI.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		// No policy outside chat.js's one (the CSP names only lever-sw).
		if name != "chatui/chat.js" && regexp.MustCompile(`createPolicy|trustedTypes`).Match(b) {
			t.Errorf("%s makes a Trusted Types policy: only chat.js's lever-sw may", name)
		}
		if name == "chatui/farview.js" {
			// The one frame, whose address FRAME checked (TestEmbedScriptsReach).
			b = bytes.Replace(b, []byte("f.setAttribute('src', want);"), nil, 1)
		}
		if name == "chatui/fileview.js" {
			// An image or a frame, only at an address OWN checked.
			b = bytes.Replace(b, []byte("if (OWN.test(url)) node.setAttribute('src', url);"), nil, 1)
		}
		if m := chatSinkRE.Find(b); m != nil {
			t.Errorf("%s contains %q: the chat page writes network text as text only", name, m)
		}
	}
	if sw, _ := chatUI.ReadFile("chatui/sw.js"); len(regexp.MustCompile(`openWindow\(`).FindAll(sw, -1)) != 1 {
		t.Error("sw.js must call openWindow( exactly once")
	}
	// The one method named open is attach.js's upload XMLHttpRequest.
	for _, name := range []string{"chatui/chat.js", "chatui/chatcore.js", "chatui/agentpanel.js", "chatui/roomadmin.js", "chatui/farview.js", "chatui/fileview.js", "chatui/file.js", "chatui/embedpanel.js", "chatui/embedunread.js", "chatui/sw.js"} {
		b, _ := chatUI.ReadFile(name)
		if m := regexp.MustCompile(`\.\s*open\s*\(`).Find(b); m != nil {
			t.Errorf("%s contains %q: no script but attach.js calls a method named open", name, m)
		}
	}
	// What the script may build and reach, counted: elements div, li,
	// button, span and option (voice name, set as text); text nodes (message text itself is
	// fileview.js's drawParts); href only on lever's page of one file; fetches only via the api helper and
	// read-aloud's to lever's speak route; one
	// event for the page's other scripts. A new element, attribute or request
	// shows up here to be reviewed.
	js, err := chatUI.ReadFile("chatui/chat.js")
	if err != nil {
		t.Fatal(err)
	}
	for re, want := range map[string]int{
		`createElement\(`:        25,
		`createElement\('div'\)`: 8, // a row, its meta, body, files and marks; the thinking dots' row, meta and body
		`createElement\('li'\)`:  5, // a room row, a member, a group of members, a completion, a file
		`createElement\('a'\)`:   1, // a member's link to its own instance's page (peerLinks; extlink: the href is only "#", the address is data-ext, opened through the "leaves Lever" dialog)
		// A room row's button, a member's Chat, Terminal or Details, a
		// speaker, a message's Send again (its text back in the message
		// box; nothing is sent), a picture.
		`createElement\('button'\)`:                         5,
		`createElement\('h3'\)`:                             1, // a group of members: its instance's name, set as text
		`createElement\(acts\.length \? 'button' : 'div'\)`: 1, // a member's row
		`createElement\('option'\)`:                         1,
		`createElement\('ul'\)`:                             0,
		`createElement\('span'\)`:                           3, // the dots and their fixed spoken words; span() for list text
		`createTextNode\(`:                                  2,
		// The mic's name; aria-hidden on dots; data-agent on a member, an
		// agent message's sender and a room of two's title (each a checked
		// name); aria-current on the open room; aria-pressed on Only
		// messages to me; a completion's role and aria-selected; the message box's
		// aria-expanded and aria-activedescendant (a fixed id); aria-expanded
		// on a panel's button; role button and tabindex 0 on an operator's
		// sender (agentHook, the keyboard's way to the info); data-ini, a
		// writer's initials (at most two ASCII letters or digits); the tabs'
		// fixed roles, states and ids; data-key, which the page only compares.
		`setAttribute\(`:                      39, // + a target for the dialog's link, a framed chat's new tab, aria-pressed on the framed details, aria-expanded (true or false) on its help; a peer link's href "#" and data-ext
		`setAttribute\('data-ext', address\)`: 1,  // outLink's address, from its three calls below
		`outLink\(`:                           4,  // the function, and:
		`outLink\('Open page', page, `:        1,  // chatcore.js peerPage, from config's url
		"outLink\\(`Open on \\$\\{p\\.label\\}`, p\\.chat\\)":                      1, // chatcore.js peerLink, from config's url and a checked agent name
		`outLink\('Terminal', p\.terminal, `:                                       1,
		`setAttribute\('data-ext', s\.open\)`:                                      1, // the terminal beside the chat, the same peerLink
		`setAttribute\('data-ext', p\.terminal\)`:                                  1, // the Terminal tab of another instance's agent, the same peerLink
		`setAttribute\('data-ini', initials\(`:                                     2,
		`setAttribute\('data-agent', c\.agent\)`:                                   1,
		`setAttribute\('data-agent', m\.name\)`:                                    1,
		`setAttribute\('data-agent', agent\)`:                                      1,
		`setAttribute\('role', 'button'\)`:                                         1,
		`setAttribute\('tabindex', '0'\)`:                                          1,
		`setAttribute\('data-agent', dmAgent\)`:                                    1,
		`setAttribute\('aria-activedescendant', `:                                  1,
		`setAttribute\('href', `:                                                   4, // a framed chat's new tab (a page of lever's, or a peerLink), the page of one file, "#" on a peer link, and the address the "leaves Lever" dialog names (a link the user follows; externalLink checked it)
		`setAttribute\('download', `:                                               0, // fileview.js's downloadLink
		`dispatchEvent\(`:                                                          2,
		`document\.dispatchEvent\(new CustomEvent\('lever:room', \{ detail \}\)\)`: 1,
		`document\.dispatchEvent\(new CustomEvent\('lever:agents', \{ detail: \{ login: roster\.login, tier: roster\.tier, newConversation: roster\.newConversation === true, agents \} \}\)\)`: 1,
		`new XMLHttpRequest\(`: 0, // attach.js's
		`\.\s*open\s*\(`:       0,
		`\bfetch\(`:            1, // read-aloud's; the rest go through chatcore.js's api
		`serviceWorker\.register\(swScriptURL\(\), \{ scope: '/lever/' \}\)`: 1,
		// The one Trusted Types policy, whose only output is the worker URL.
		`createPolicy\(`: 1,
		`createPolicy\('lever-sw', \{ createScriptURL: \(u\) => \{ if \(u !== '/lever/sw\.js'\) throw new TypeError\('lever-sw: refused'\); return u; \} \}\)`: 1,
		`createScriptURL\(`:                            1,
		`swPolicy\.createScriptURL\('/lever/sw\.js'\)`: 1,
		`createHTML|createScript\b`:                    0,
		`serviceWorker\.register\(`:                    1,
		`pushManager\.subscribe\(`:                     1,
		`new EventSource\(`:                            1,
		// Dictation and read-aloud post only to lever's routes; speech is the
		// browser's synthesis or lever's server voice, never a network voice.
		`'/lever/api/voice/transcribe'`: 1,
		`'/lever/api/voice/speak'`:      1,
		`'X-Lever-Voice': '1'`:          2,
		`createBufferSource\(`:          2, // dictation's resampling and read-aloud's playback
		`decodeAudioData\(`:             2, // the same two
		`getUserMedia\(`:                1,
		`speechSynthesis\.speak\(`:      2, // a message, and the empty utterance that unlocks the device voice on a tap
		`pickVoice\(`:                   2,
		`location\.reload\(\)`:          0,
	} {
		if got := len(regexp.MustCompile(re).FindAll(js, -1)); got != want {
			t.Errorf("chat.js has %d of %s, want %d: review what the new one writes or requests", got, re, want)
		}
	}
	// The files' scripts, counted the same way. attach.js: the one upload, to
	// a room's own route. fileview.js: elements with text only, one frame with
	// no origin of its own, the download's address, "#" on a web address
	// (drawParts), a chat hook's link, which the host checked and notesAnswer
	// checks again, and the address as written. file.js only reads.
	for name, counts := range map[string]map[string]int{
		"attach.js": {
			`new XMLHttpRequest\(`: 1, `\.\s*open\s*\(`: 1, "xhr\\.open\\('POST', under\\(`\\$\\{roomPath\\(f\\.room\\)\\}/files`\\)\\)": 1,
			`'X-Lever-Upload', '1'`: 1, `\bfetch\(|new EventSource|WebSocket|dispatchEvent`: 0, `'href'|'src'`: 0, `createElement\(`: 3, `method: 'DELETE'`: 1,
		},
		"fileview.js": {
			`createElement\(`: 1, `make\('iframe'`: 1, `'sandbox', scripts \? 'allow-scripts' : ''`: 1, `allow-same-origin`: 0,
			`setAttribute\('href', `: 3, `setAttribute\('href', p\.href\)`: 1, `setAttribute\('data-ext', p\.text\)`: 1, `setAttribute\('src'`: 1,
			`XMLHttpRequest|\bfetch\(|new EventSource|WebSocket|dispatchEvent|postMessage`: 0,
		},
		"file.js": {
			`createElement\(|setAttribute\(`: 0, `XMLHttpRequest|\bfetch\(|new EventSource|WebSocket|method:`: 0,
		},
	} {
		b, err := chatUI.ReadFile("chatui/" + name)
		if err != nil {
			t.Fatal(err)
		}
		for re, want := range counts {
			if got := len(regexp.MustCompile(re).FindAll(b, -1)); got != want {
				t.Errorf("%s has %d of %s, want %d: review what the new one writes or requests", name, got, re, want)
			}
		}
	}
	// agentpanel.js, the operator's agent tools, counted the same way:
	// list text in option, dt and dd, set as text; href only on lever's
	// terminal route, from terminalPath (a checked, encoded agent name);
	// fetches only via its api helper and its live stream reader; one event
	// asking chat.js for the lists again, one for them to be read again and
	// one for the Chat tab; no other origin.
	panel, err := chatUI.ReadFile("chatui/agentpanel.js")
	if err != nil {
		t.Fatal(err)
	}
	for re, want := range map[string]int{
		`createElement\(`:           3,
		`createElement\('span'\)`:   0,
		`createElement\('button'\)`: 0,
		`createElement\('option'\)`: 1,
		`createElement\('dt'\)`:     1,
		`createElement\('dd'\)`:     1,
		`createTextNode\(`:          0,
		// href from terminalPath; the live panel's role and label, fixed words.
		`setAttribute\(`:                 2,
		`setAttribute\('href', p\)`:      1,
		`const p = terminalPath\(name\)`: 1,
		"return NAME\\.test\\(str\\(name\\)\\) \\? under\\(`/lever/terminal/\\$\\{encodeURIComponent\\(name\\)\\}`\\) : '';": 1,
		`dispatchEvent\(`: 4,
		`document\.dispatchEvent\(new CustomEvent\('lever:view', \{ detail: \{ view: 'chat', beside: terminal \} \}\)\)`: 1,
		`document\.dispatchEvent\(new CustomEvent\('lever:room-request'\)\)`:                                             1,
		`document\.dispatchEvent\(new CustomEvent\('lever:clear-history', \{ detail: \{ opener: from \} \}\)\)`:          1,
		`document\.dispatchEvent\(new CustomEvent\('lever:reload'\)\)`:                                                   1,
		`\bfetch\(`: 1,
		`fetch\(under\(agentPath\(me\.name, 'live'\)\), \{ credentials: 'same-origin', redirect: 'manual'`: 1,
		`new EventSource\(|XMLHttpRequest|sendBeacon|WebSocket`:                                            0,
		`https?:|//[a-z]`:           0,
		`createPolicy|trustedTypes`: 0,
		`\.style\b`:                 0,
	} {
		if got := len(regexp.MustCompile(re).FindAll(panel, -1)); got != want {
			t.Errorf("agentpanel.js has %d of %s, want %d: review what the new one writes or requests", got, re, want)
		}
	}
	// sidecol.js sets one style, the column's width: a clamped number of
	// pixels, through the CSSOM (which style-src allows), never markup.
	side, err := chatUI.ReadFile("chatui/sidecol.js")
	if err != nil {
		t.Fatal(err)
	}
	for re, want := range map[string]int{
		`\.style\b`: 1,
		"style\\.setProperty\\('--livew', `\\$\\{w\\}px`\\)":     1,
		`createElement|setAttribute|\bfetch\(|innerHTML|https?:`: 0,
	} {
		if got := len(regexp.MustCompile(re).FindAll(side, -1)); got != want {
			t.Errorf("sidecol.js has %d of %s, want %d", got, re, want)
		}
	}
	// roomadmin.js, the room and agent dialogs: plain elements with text
	// only, fixed lever routes only, two attributes that carry no network
	// text but the broker's checked names (aria-label on a member's button),
	// one event back to chat.js (lever:open-room, or lever:reload). A room's
	// own routes are built from its checked id (roomPath); the one body a
	// DELETE carries is the fixed force of "Delete anyway".
	adm, err := chatUI.ReadFile("chatui/roomadmin.js")
	if err != nil {
		t.Fatal(err)
	}
	for re, want := range map[string]int{
		`createElement\(`:                              1, // make()
		`createElement\(tag\)`:                         1,
		`createTextNode\(`:                             1,
		`\bfetch\(`:                                    0, // chatcore.js's api helper
		`setAttribute\(`:                               8,
		`setAttribute\('aria-labelledby', id\)`:        1,
		`setAttribute\('role', 'alert'\)`:              2,
		`setAttribute\('role', 'status'\)`:             1, // a change the chat server has yet to take
		`setAttribute\('aria-label', 'Members'\)`:      1,
		`setAttribute\('aria-describedby', hint\.id\)`: 1,
		`setAttribute\('aria-label', isMe\(m\)`:        1,
		`dispatchEvent\(`:                              1,
		`document\.dispatchEvent\(new CustomEvent\(name, \{ detail, cancelable: true \}\)\)`: 1,
		"setAttribute\\('aria-label', `Chat with ":                                           1,
		`detail\.room \|\| detail\.agent \? 'lever:open-room' : 'lever:reload'`:              1,
		`innerText|outerText|\.html\b`:                                                       0,
		`'/lever/api/[^']*'`:                                                                 6, // each named below
		`'/lever/api/rooms'`:                                                                 1,
		`'/lever/api/rooms/candidates'`:                                                      2,
		`'/lever/api/rooms/instances'`:                                                       1, // the new-room form's other instances, on a hub
		`'/lever/api/templates'`:                                                             1,
		`'/lever/api/agents'`:                                                                1,
		"`\\$\\{roomPath\\(":                                                                 5, // members, members/remove, name (rename), clear, and the members add after a start
		`roomPath\(r\.id\), forced \? \{ method: 'DELETE', headers: \{ Accept: 'application/json', 'Content-Type': 'application/json' \}, body: JSON\.stringify\(\{ force: true \}\) \} : \{ method: 'DELETE' \}\)`: 1,
		`method: 'DELETE'`:        2, // the two halves of that one call
		`body: JSON\.stringify\(`: 1, // force only; every other body goes through postJSON
		`new EventSource|XMLHttpRequest|WebSocket|serviceWorker|sendBeacon`: 0,
		`localStorage|sessionStorage|document\.cookie`:                      0,
	} {
		if got := len(regexp.MustCompile(re).FindAll(adm, -1)); got != want {
			t.Errorf("roomadmin.js has %d of %s, want %d: review what the new one writes or requests", got, re, want)
		}
	}
	// chatcore.js: the one api helper the three scripts share, to a path its
	// caller gives (each a fixed lever route or one built from a checked
	// name or id), credentials same-origin, never following a redirect.
	core, err := chatUI.ReadFile("chatui/chatcore.js")
	if err != nil {
		t.Fatal(err)
	}
	for re, want := range map[string]int{
		`\bfetch\(`: 1,
		`fetch\(under\(path\), \{ credentials: 'same-origin', redirect: 'manual'`: 1,
		`createElement\(|createTextNode\(|setAttribute\(|dispatchEvent\(`:         0,
		`new EventSource|XMLHttpRequest|WebSocket|serviceWorker|sendBeacon`:       0,
		`https?:|//[a-z]`: 0,
		// PEER_ORIGIN, the shape of a pinned instance's page address
		// (config's url, from the agent list's peers): checked, never
		// fetched; written with [:][/][/] as externalLink is, so no page
		// asset names an outside URL (TestPageAssetsNameNoOutsideURL).
		`const PEER_ORIGIN = /\^https\[:\]\[/\]\[/\]\[A-Za-z0-9\.-\]\{1,253\}\(\?::\[0-9\]\{1,5\}\)\?\$/;`: 1,
	} {
		if got := len(regexp.MustCompile(re).FindAll(core, -1)); got != want {
			t.Errorf("chatcore.js has %d of %s, want %d: review what the new one writes or requests", got, re, want)
		}
	}
	page, err := chatUI.ReadFile("chatui/chat.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(page)
	for _, re := range []string{`(?i)<script(?:\s[^>]*)?>\s*[^<\s]`, `(?i)\son[a-z]+\s*=`, `(?i)\sstyle\s*=`, `(?i)<style`, `(?i)<iframe|<object|<embed|<base`,
		`(?i)(?:src|href)\s*=\s*["']?(?:https?:)?//`} {
		if m := regexp.MustCompile(re).FindString(html); m != "" {
			t.Errorf("chat.html matches %s (%q): no inline code, no inline style, no other origin", re, m)
		}
	}
	css, err := chatUI.ReadFile("chatui/chat.css")
	if err != nil {
		t.Fatal(err)
	}
	if m := regexp.MustCompile(`(?i)url\s*\(|@import|expression\s*\(`).Find(css); m != nil {
		t.Errorf("chat.css contains %q: it loads nothing", m)
	}
}

// The worker has push and click handlers only: nothing between the page and
// its requests.
func TestServiceWorkerIsPushOnly(t *testing.T) {
	js, err := chatUI.ReadFile("chatui/sw.js")
	if err != nil {
		t.Fatal(err)
	}
	for re, want := range map[string]int{
		`addEventListener\(`:                    2,
		`addEventListener\('push'`:              1,
		`addEventListener\('notificationclick'`: 1,
		`addEventListener\(\s*['"]fetch`:        0,
		`\bcaches\b`:                            0,
		`importScripts`:                         0,
		`skipWaiting|clients\.claim`:            0,
		`\bfetch\(`:                             1,
		`getList\('/lever/api/agents'\)`:        1,
		`getList\('/lever/api/rooms'\)`:         1,
		`openWindow\(`:                          1,
	} {
		if got := len(regexp.MustCompile(re).FindAll(js, -1)); got != want {
			t.Errorf("sw.js has %d of %s, want %d", got, re, want)
		}
	}
}

// The page draws a room by its shape (direct, agents, group), a display
// hint: no script reads a room's kind.
func TestChatPageReadsNoRoomKind(t *testing.T) {
	names, err := fs.Glob(chatUI, "chatui/*.js")
	if err != nil || len(names) == 0 {
		t.Fatalf("no scripts: %v", err)
	}
	re := regexp.MustCompile(`\b(r|room|detail)\.kind\b|\bKINDS\b`)
	for _, name := range names {
		b, _ := chatUI.ReadFile(name)
		if m := re.Find(b); m != nil {
			t.Errorf("%s reads %q: branch on the room's shape", name, m)
		}
	}
}

// TestChatPageJS runs chatui/*.test.mjs when node is installed.
func TestChatPageJS(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed; chatui/*.test.mjs not run")
	}
	cmd := exec.Command(node, "--test")
	cmd.Dir = "chatui"
	cmd.Env = append(os.Environ(), "NODE_NO_WARNINGS=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node --test: %v\n%s", err, out)
	}
}

func TestChatPageEmbedsOnlyThePage(t *testing.T) {
	entries, err := chatUI.ReadDir("chatui")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	want := "agentpanel.js,apple-touch-icon.png,attach.js,base.js,chat.css,chat.html,chat.js,chatcore.js,embed.css,embedpanel.html,embedpanel.js,embedterminal.html,embedunread.html,embedunread.js,farview.js,file.html,file.js,fileview.js,icon-192.png,icon-512.png,icon-maskable-512.png,roomadmin.js,sidecol.js,sw.js," +
		"terminal.css,terminal.html,terminal.js,vendor"
	if got := strings.Join(names, ","); got != want {
		t.Fatalf("embedded %s, want only the page's files: %s", got, want)
	}
	vendor, err := chatUI.ReadDir("chatui/vendor/xterm")
	if err != nil {
		t.Fatal(err)
	}
	names = nil
	for _, e := range vendor {
		names = append(names, e.Name())
	}
	if got := strings.Join(names, ","); got != "LICENSE,xterm.css,xterm.js" {
		t.Fatalf("embedded vendor/xterm: %s", got)
	}
}

func TestChatManifest(t *testing.T) {
	hub := newPageHub(t)
	h := newTestHandler(chatConfig(t, hub))
	rw := chatDo(h, chatOp, "GET", chatManifestPath)
	if rw.Code != http.StatusOK || rw.Header().Get("Content-Type") != "application/manifest+json" {
		t.Fatalf("%d %q, want 200 application/manifest+json", rw.Code, rw.Header().Get("Content-Type"))
	}
	var m chatManifest
	if err := json.Unmarshal(rw.Body.Bytes(), &m); err != nil {
		t.Fatalf("manifest is not JSON: %v\n%s", err, rw.Body)
	}
	if m.Name != "boss · lever" || m.ShortName != "boss" || m.ID != "/lever/chat" || m.StartURL != "/lever/chat" ||
		m.Scope != "/lever/" || m.Display != "standalone" || m.BackgroundColor != "#12383b" || m.ThemeColor != "#12383b" {
		t.Errorf("manifest %+v", m)
	}
	css, err := chatUI.ReadFile("chatui/chat.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"--side: " + m.BackgroundColor + ";", "--side: " + m.ThemeColor + ";"} {
		if !strings.Contains(string(css), token) {
			t.Errorf("chat.css has no %q", token)
		}
	}
	var got []string
	for _, ic := range m.Icons {
		got = append(got, ic.Src+" "+ic.Sizes+" "+ic.Type+" "+ic.Purpose)
	}
	if want := "/lever/icon-192.png 192x192 image/png any,/lever/icon-512.png 512x512 image/png any," +
		"/lever/icon-maskable-512.png 512x512 image/png maskable"; strings.Join(got, ",") != want {
		t.Errorf("icons %v, want %s", got, want)
	}
	icons := map[string]int{"/lever/apple-touch-icon.png": 180}
	for _, ic := range m.Icons {
		var n int
		if _, err := fmt.Sscanf(ic.Sizes, "%dx", &n); err != nil {
			t.Fatal(err)
		}
		icons[ic.Src] = n
	}
	for src, size := range icons {
		rw := chatDo(h, chatOp, "GET", src)
		cfg, err := png.DecodeConfig(rw.Body)
		if rw.Code != http.StatusOK || err != nil || cfg.Width != size || cfg.Height != size {
			t.Errorf("%s: %d, %dx%d (%v), want a %dx%d PNG", src, rw.Code, cfg.Width, cfg.Height, err, size, size)
		}
	}
	// The manifest link sends credentials: a cookie-authenticating front
	// would otherwise refuse the fetch and the page could not install.
	page := chatDo(h, chatOp, "GET", chatPagePath).Body.String()
	for _, link := range []string{`<link rel="manifest" href="manifest.webmanifest" crossorigin="use-credentials">`, `<link rel="apple-touch-icon" href="apple-touch-icon.png">`} {
		if !strings.Contains(page, link) {
			t.Errorf("chat.html lacks %s", link)
		}
	}
	if got := hub.reached(); len(got) != 0 {
		t.Fatalf("the hub was asked for the app's files: %v", got)
	}
}

func TestChatManifestShortName(t *testing.T) {
	for in, want := range map[string]string{"assistant": "assistant", "a-very-long-instance-name": "a-very-long-", "ééééééééééééé": "éééééééééééé"} {
		if got := chatManifestFor(in, "").ShortName; got != want {
			t.Errorf("short name for %q = %q, want %q", in, got, want)
		}
	}
}

// A contact lands on the page; nothing else is there for it.
func TestChatPageForContacts(t *testing.T) {
	var lines []AuditLine
	cfg := chatConfig(t, nil)
	cfg.Audit = func(l AuditLine) { lines = append(lines, l) }
	h := newTestHandler(cfg)
	for _, m := range []string{"GET", "HEAD"} {
		if rw := chatDo(h, "c@x", m, "/"); rw.Code != http.StatusFound || rw.Header().Get("Location") != chatPagePath {
			t.Errorf("%s / as a contact: %d %q, want 302 %s", m, rw.Code, rw.Header().Get("Location"), chatPagePath)
		}
		for _, p := range []string{"/agents", "/chat/dm/" + url.PathEscape("dm:agent:id-w1:user:u-c"), "/settings", "/agents/" + chatMgrID + "/terminal"} {
			if rw := chatDo(h, "c@x", m, p); rw.Code != http.StatusNotFound {
				t.Errorf("%s %s as a contact: %d, want 404", m, p, rw.Code)
			}
		}
	}
	for _, p := range []string{chatPagePath, "/lever/chat.js", "/lever/chatcore.js", "/lever/roomadmin.js", "/lever/chat.css", "/lever/icon-192.png", chatManifestPath, chatAgentsPath} {
		if rw := chatDo(h, "c@x", "GET", p); rw.Code != http.StatusOK {
			t.Errorf("GET %s as a contact: %d", p, rw.Code)
		}
	}
	for p, code := range map[string]int{"/lever/api/chat": 404, "/lever/nope": 404} {
		if rw := chatDo(h, "c@x", "GET", p); rw.Code != code {
			t.Errorf("GET %s: %d, want %d", p, rw.Code, code)
		}
	}
	if rw := chatDo(h, "c@x", "POST", chatPagePath, "Origin", "https://"+testServeHost); rw.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST %s: %d, want 405", chatPagePath, rw.Code)
	}
	// POST /lever/api/agents starts an agent: an operator's action.
	if rw := chatDo(h, "c@x", "POST", chatAgentsPath, "Origin", "https://"+testServeHost); rw.Code != http.StatusForbidden {
		t.Errorf("POST %s as a contact: %d, want 403", chatAgentsPath, rw.Code)
	}
	for _, l := range lines {
		if l.TSLogin != "c@x" || (l.Decision != DecisionAllow && l.Decision != DecisionNotFound && l.Decision != DecisionDenyAction && l.Decision != DecisionDenyWrite) {
			t.Errorf("audit %+v", l)
		}
	}
}

func TestContactManifestIsGeneric(t *testing.T) {
	hub := newPageHub(t)
	h := newTestHandler(chatConfig(t, hub))
	c := chatDo(h, "c@x", "GET", chatManifestPath)
	o := chatDo(h, chatOp, "GET", chatManifestPath)
	if strings.Contains(c.Body.String(), "boss") || !strings.Contains(o.Body.String(), "boss") {
		t.Fatalf("contact manifest %s / operator manifest %s", c.Body, o.Body)
	}
	var m chatManifest
	if err := json.Unmarshal(c.Body.Bytes(), &m); err != nil || m.Name != "Chat · lever" || m.ShortName != "Chat" || m.StartURL != chatPagePath {
		t.Fatalf("contact manifest %+v %v", m, err)
	}
	if c.Header().Get("ETag") == o.Header().Get("ETag") {
		t.Fatal("two manifests share an ETag")
	}
}
