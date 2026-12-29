package remoteproxy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

// etagOfBody is the tag every file has with no prefix: its bytes' hash.
func etagOfBody(b string) string {
	sum := sha256.Sum256([]byte(b))
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

// With no prefix every answer has exactly these headers: written out, not computed from the code under test.
func TestNoPrefixAnswersAreExact(t *testing.T) {
	const (
		chatCSP = "default-src 'none'; script-src mac.ts.net/lever/agentpanel.js mac.ts.net/lever/attach.js mac.ts.net/lever/base.js mac.ts.net/lever/chat.js mac.ts.net/lever/chatcore.js mac.ts.net/lever/farview.js mac.ts.net/lever/fileview.js mac.ts.net/lever/roomadmin.js mac.ts.net/lever/sidecol.js; style-src mac.ts.net/lever/; connect-src 'self'; " +
			"img-src mac.ts.net/lever/; manifest-src mac.ts.net/lever/; base-uri 'none'; form-action 'none'; " +
			"frame-ancestors 'none'; require-trusted-types-for 'script'; trusted-types 'none'"
		termCSP = "default-src 'none'; script-src mac.ts.net/lever/base.js mac.ts.net/lever/terminal.js mac.ts.net/lever/vendor/xterm/xterm.js; style-src mac.ts.net/lever/ 'unsafe-inline'; " +
			"connect-src 'self' wss://mac.ts.net; img-src mac.ts.net/lever/; manifest-src mac.ts.net/lever/; base-uri 'none'; " +
			"form-action 'none'; frame-ancestors 'none'; require-trusted-types-for 'script'; trusted-types 'none'"
		pushCSP = "default-src 'none'; script-src mac.ts.net/lever/agentpanel.js mac.ts.net/lever/attach.js mac.ts.net/lever/base.js mac.ts.net/lever/chat.js mac.ts.net/lever/chatcore.js mac.ts.net/lever/farview.js mac.ts.net/lever/fileview.js mac.ts.net/lever/roomadmin.js mac.ts.net/lever/sidecol.js; style-src mac.ts.net/lever/; connect-src 'self'; " +
			"img-src mac.ts.net/lever/; manifest-src mac.ts.net/lever/; worker-src mac.ts.net/lever/sw.js; base-uri 'none'; " +
			"form-action 'none'; frame-ancestors 'none'; require-trusted-types-for 'script'; trusted-types lever-sw"
		html, js, text = "text/html; charset=utf-8", "text/javascript; charset=utf-8", "text/plain; charset=utf-8"
	)
	plain := newTestHandler(chatConfig(t, newPageHub(t)))
	withPush, _ := pushConfig(t, newPageHub(t), &fakeSender{}, nil)
	push := newTestHandler(withPush)
	for _, c := range []struct {
		name, path, csp, ctype string
		h                      http.Handler
		status                 int
		file                   bool // has an ETag, and a 304 for it
		more                   map[string]string
	}{
		{"chat", "/lever/chat", chatCSP, html, plain, 200, true, nil},
		{"chat, push on", "/lever/chat", pushCSP, html, push, 200, true, nil},
		{"worker", "/lever/sw.js", pushCSP, js, push, 200, true, nil},
		{"terminal", "/lever/terminal/w1", termCSP, html, plain, 200, true,
			map[string]string{"Cross-Origin-Opener-Policy": "same-origin", "Cross-Origin-Resource-Policy": "same-origin"}},
		{"script", "/lever/chat.js", chatCSP, js, plain, 200, true, nil},
		{"terminal script", "/lever/terminal.js", chatCSP, js, plain, 200, true, map[string]string{"Cross-Origin-Resource-Policy": "same-origin"}},
		{"manifest", "/lever/manifest.webmanifest", chatCSP, "application/manifest+json", plain, 200, true, nil},
		{"root", "/", chatCSP, text, plain, 302, false, map[string]string{"Location": "/lever/chat"}},
		{"stable link", "/lever/go/w1/chat", chatCSP, text, plain, 303, false, map[string]string{"Location": "/lever/chat#agent=w1"}},
		{"unknown stable link", "/lever/go/nobody/chat", chatCSP, html, plain, 404, false, nil},
		{"no such path", "/lever/nope", chatCSP, text, plain, 404, false, nil},
	} {
		want := http.Header{"Content-Security-Policy": {c.csp}, "Content-Type": {c.ctype}, "X-Content-Type-Options": {"nosniff"},
			"X-Frame-Options": {"DENY"}, "Referrer-Policy": {"no-referrer"}, "Cache-Control": {"no-store"},
			"Cross-Origin-Resource-Policy": {"same-origin"}}
		for k, v := range c.more {
			want.Set(k, v)
		}
		rw := chatDo(c.h, chatOp, "GET", c.path)
		if c.file {
			want.Set("Cache-Control", "private, no-cache")
			want.Set("ETag", etagOfBody(rw.Body.String()))
		}
		if rw.Code != c.status || !reflect.DeepEqual(rw.Header(), want) {
			t.Errorf("%s: %d\n got %v\nwant %d\n     %v", c.name, rw.Code, rw.Header(), c.status, want)
		}
		if c.file {
			again := chatDo(c.h, chatOp, "GET", c.path, "If-None-Match", want.Get("ETag"))
			if again.Code != http.StatusNotModified || again.Body.Len() != 0 || !reflect.DeepEqual(again.Header(), want) {
				t.Errorf("%s: revalidation %d %v", c.name, again.Code, again.Header())
			}
		}
	}
	manifest := `{"name":"boss · lever","short_name":"boss","id":"/lever/chat","start_url":"/lever/chat","scope":"/lever/",` +
		`"display":"standalone","background_color":"#12383b","theme_color":"#12383b","icons":[` +
		`{"src":"/lever/icon-192.png","sizes":"192x192","type":"image/png","purpose":"any"},` +
		`{"src":"/lever/icon-512.png","sizes":"512x512","type":"image/png","purpose":"any"},` +
		`{"src":"/lever/icon-maskable-512.png","sizes":"512x512","type":"image/png","purpose":"maskable"}]}`
	if got := chatDo(plain, chatOp, "GET", chatManifestPath).Body.String(); got != manifest {
		t.Errorf("manifest\n got %s\nwant %s", got, manifest)
	}
}

func TestFrontPrefix(t *testing.T) {
	long := "/" + strings.Repeat("a", maxPrefixLen-1)
	for v, want := range map[string]string{"": "", "/": "", "/s/lab": "/s/lab", "/s/lab/": "/s/lab", "/a.b_c~d-1/..a/...": "/a.b_c~d-1/..a/...", long: long} {
		if got, ok := frontPrefix(&http.Request{Header: http.Header{prefixHeader: {v}}}); !ok || got != want {
			t.Errorf("%q: %q %v, want %q", v, got, ok, want)
		}
	}
	if got, ok := frontPrefix(&http.Request{Header: http.Header{}}); !ok || got != "" {
		t.Errorf("no header: %q %v", got, ok)
	}
	for _, v := range badPrefixes {
		if got, ok := frontPrefix(&http.Request{Header: http.Header{prefixHeader: v}}); ok || got != "" {
			t.Errorf("%.80q: %q %v, want a refusal", v, got, ok)
		}
	}
}

var badPrefixes = [][]string{
	{"s/lab"}, {"//"}, {"//evil.test"}, {"/s//lab"}, {"/s/lab//"}, {"/."}, {"/.."}, {"/s/../lab"}, {"/s/./lab"}, {"/s/.."},
	{"/s/%2e%2e"}, {"/s/a%2Fb"}, {`/\evil.test`}, {"/s/a b"}, {"/s/a;script-src *"}, {"/s/a,b"}, {"/s/a, /s/b"}, {"/s/a'"}, {"/s/é"},
	{"/s/a?x"}, {"/s/a#x"}, {"/s/@evil.test"}, {"/s:80"}, {"https://evil.test/s"}, {"/s/\t"}, {"/s/a\r\nX: y"}, {"*"},
	{"/" + strings.Repeat("a", maxPrefixLen)}, {"/s/lab", "/s/lab"}, {"", "/s/lab"}, {"/s/lab", ""},
}

// Under a prefix each source names <prefix>/lever/ and is as tight as it is
// without one, the ETag is the prefix's own, and Vary says why.
func TestPrefixPolicy(t *testing.T) {
	const lab = "default-src 'none'; script-src mac.ts.net/s/lab/lever/agentpanel.js mac.ts.net/s/lab/lever/attach.js mac.ts.net/s/lab/lever/base.js mac.ts.net/s/lab/lever/chat.js mac.ts.net/s/lab/lever/chatcore.js mac.ts.net/s/lab/lever/farview.js mac.ts.net/s/lab/lever/fileview.js mac.ts.net/s/lab/lever/roomadmin.js mac.ts.net/s/lab/lever/sidecol.js; style-src mac.ts.net/s/lab/lever/; connect-src 'self'; " +
		"img-src mac.ts.net/s/lab/lever/; manifest-src mac.ts.net/s/lab/lever/; base-uri 'none'; form-action 'none'; " +
		"frame-ancestors 'none'; require-trusted-types-for 'script'; trusted-types 'none'"
	const term = "default-src 'none'; script-src mac.ts.net/s/lab/lever/base.js mac.ts.net/s/lab/lever/terminal.js mac.ts.net/s/lab/lever/vendor/xterm/xterm.js; style-src mac.ts.net/s/lab/lever/ 'unsafe-inline'; " +
		"connect-src 'self' wss://mac.ts.net; img-src mac.ts.net/s/lab/lever/; manifest-src mac.ts.net/s/lab/lever/; base-uri 'none'; " +
		"form-action 'none'; frame-ancestors 'none'; require-trusted-types-for 'script'; trusted-types 'none'"
	// Push is on, but not under a prefix: the policy names no worker.
	cfg, _ := pushConfig(t, newPageHub(t), &fakeSender{}, nil)
	h := newTestHandler(cfg)
	for path, csp := range map[string]string{"/lever/chat": lab, "/lever/terminal/w1": term, "/lever/chat.js": lab, chatManifestPath: lab} {
		tags := map[string]string{}
		for _, prefix := range []string{"", "/s/lab", "/s/two"} {
			rw := chatDo(h, chatOp, "GET", path, prefixHeader, prefix)
			tag := rw.Header().Get("ETag")
			if rw.Code != http.StatusOK || tag == "" || tags[tag] != "" {
				t.Errorf("%s at %q: %d, ETag %q (also of %q)", path, prefix, rw.Code, tag, tags[tag])
			}
			tags[tag] = prefix + " "
			if prefix == "/s/lab" && rw.Header().Get("Content-Security-Policy") != csp {
				t.Errorf("%s\n got %s\nwant %s", path, rw.Header().Get("Content-Security-Policy"), csp)
			}
			if got := rw.Header().Values("Vary"); prefix != "" && !reflect.DeepEqual(got, []string{"X-Forwarded-Prefix"}) || prefix == "" && got != nil {
				t.Errorf("%s at %q: Vary %q", path, prefix, got)
			}
		}
		for tag, of := range tags {
			for _, sent := range []string{"/s/lab", "/s/lab/"} {
				rw := chatDo(h, chatOp, "GET", path, prefixHeader, sent, "If-None-Match", tag)
				want := http.StatusOK
				if of == "/s/lab " {
					want = http.StatusNotModified
				}
				if rw.Code != want || rw.Header().Get("Content-Security-Policy") != csp {
					t.Errorf("%s at %q with the tag of %q: %d, want %d", path, sent, of, rw.Code, want)
				}
			}
		}
	}

	for path, want := range map[string]string{"/": "/s/lab/lever/chat", "/lever/go/w1/chat": "/s/lab/lever/chat#agent=w1"} {
		if got := chatDo(h, chatOp, "GET", path, prefixHeader, "/s/lab").Header().Get("Location"); got != want {
			t.Errorf("%s: Location %q, want %q", path, got, want)
		}
	}
	var m chatManifest
	body := chatDo(h, chatOp, "GET", chatManifestPath, prefixHeader, "/s/lab").Body.Bytes()
	if err := json.Unmarshal(body, &m); err != nil || m.ID != "/s/lab/lever/chat" || m.StartURL != m.ID || m.Scope != "/s/lab/lever/" ||
		m.Icons[0].Src != "/s/lab/lever/icon-192.png" {
		t.Errorf("manifest %v %s", err, body)
	}
	refused := chatDo(h, chatOp, "GET", "/lever/chat.js", prefixHeader, "/s/lab", "Sec-Fetch-Site", "cross-site",
		"Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "document")
	if refused.Code != http.StatusForbidden || !strings.Contains(refused.Body.String(), `<a href="/s/lab/">`) {
		t.Errorf("a refused navigation: %d %s", refused.Code, refused.Body)
	}
}

// A bad header is refused with fixed words. Its value reaches no header, no
// body and no audit line.
func TestBadPrefixIsRefused(t *testing.T) {
	var lines []AuditLine
	cfg := chatConfig(t, newPageHub(t))
	cfg.Audit = func(l AuditLine) { lines = append(lines, l) }
	h := newTestHandler(cfg)
	do := func(login, path string, values []string) *httptest.ResponseRecorder {
		req := proxyRequest("GET", path, nil)
		req.Header.Set("Tailscale-User-Login", login)
		req.Header[prefixHeader] = values
		rw := httptest.NewRecorder()
		h.ServeHTTP(rw, req)
		return rw
	}
	for _, v := range badPrefixes {
		for path, body := range map[string]string{"/": "bad X-Forwarded-Prefix\n", "/lever/chat": "bad X-Forwarded-Prefix\n",
			chatAgentsPath: `{"error":"bad-X-Forwarded-Prefix"}`} {
			lines = nil
			rw := do(chatOp, path, v)
			if rw.Code != http.StatusBadRequest || rw.Body.String() != body {
				t.Fatalf("%.80q %s: %d %q", v, path, rw.Code, rw.Body)
			}
			want := http.Header{"Content-Security-Policy": {chatCSPFor(testServeHost, "", false)}, "Content-Type": {"text/plain; charset=utf-8"},
				"X-Content-Type-Options": {"nosniff"}, "X-Frame-Options": {"DENY"}, "Referrer-Policy": {"no-referrer"}, "Cache-Control": {"no-store"},
				"Cross-Origin-Resource-Policy": {"same-origin"}}
			if path == chatAgentsPath {
				want.Set("Content-Type", "application/json")
			}
			if !reflect.DeepEqual(rw.Header(), want) {
				t.Errorf("%.80q %s: headers %v", v, path, rw.Header())
			}
			if len(lines) != 1 {
				t.Fatalf("%d audit lines", len(lines))
			}
			lines[0].Time = AuditLine{}.Time
			if got, want := fmt.Sprintf("%+v", lines[0]), fmt.Sprintf("%+v", AuditLine{TSLogin: chatOp, Method: "GET", Path: path,
				Decision: DecisionDenyPrefix, Status: http.StatusBadRequest}); got != want {
				t.Errorf("audit line %s, want %s", got, want)
			}
		}
	}
	// Who is asking is decided first.
	if rw := do("stranger@x", "/lever/chat", []string{"//evil.test"}); rw.Code != http.StatusForbidden {
		t.Errorf("a stranger: %d, want 403", rw.Code)
	}
}

// The documents name their own files relative to themselves, so a page whose
// address and header disagree asks for nothing outside its address; and the
// line it then shows is in the document, hidden only by its own stylesheet.
func TestDocumentsWithoutTheirFiles(t *testing.T) {
	for doc, css := range map[string]string{"chatui/chat.html": "chatui/chat.css", "chatui/terminal.html": "chatui/terminal.css"} {
		page, err := chatUI.ReadFile(doc)
		if err != nil {
			t.Fatal(err)
		}
		style, err := chatUI.ReadFile(css)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(page), `"/lever/`) || strings.Count(string(page), `<p class="unloaded">`) != 1 ||
			!strings.Contains(string(page), `class="app" hidden>`) {
			t.Errorf("%s: an absolute path, or no line for a page without its files", doc)
		}
		if !strings.Contains(string(style), ".unloaded { display: none; }") || !strings.Contains(string(style), "[hidden]:not(.app) {") {
			t.Errorf("%s: it does not swap the line for the page", css)
		}
	}
}
